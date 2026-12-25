package cli

// TestWorkflowE2EEmptyDirToDistributedPipeline is the end-to-end acceptance
// test for ADR 0003 section 7 (ten-minute quickstart). It starts from an empty
// temp directory and executes the documented local-to-distributed workflow:
//
//	sandman init python-etl python-etl-demo
//	cd python-etl-demo
//	sandman validate sandman.yaml
//	sandman dev                                   # Ctrl-C stops cleanly
//	# while dev is running:
//	sandman plan sandman.yaml --context dev --json
//	sandman status sandman.yaml --context dev --json
//	# second, distributed control plane on loopback with a worker:
//	sandman worker -control http://127.0.0.1:<prod> -name workflow-prod-worker -port 0 -label cpu
//	sandman plan sandman.yaml --context prod --json
//	sandman apply sandman.yaml --context prod --json
//	sandman put data/orders.csv raw@master:orders.csv --addr 127.0.0.1:<prod>
//	sandman status sandman.yaml --context prod --json
//	sandman ls transform@master --addr 127.0.0.1:<prod>
//	sandman get transform@master:summary.json --addr 127.0.0.1:<prod>
//	sandman logs --job <job> --addr 127.0.0.1:<prod>
//	sandman apply sandman.yaml --context prod --json  # no-op rerun
//
// Quickstart notes: this test uses the long-running `sandman dev` form
// (quickstart step 3) instead of `dev --once` (step 2) so local artifacts,
// logs, and `--context dev` status can be verified against the live isolated
// control plane before Ctrl-C cleanly stops it. Both local and distributed
// job logs are readable with either the positional job id or `--job <id>`.
//
// Test-only isolation notes (both are user-owned / test-local, not production
// behavior): loopback ports are chosen ephemeral and written into the
// user-owned .sandman/contexts.yaml dev/prod entries so --context dev and
// --context prod select their own daemons; and the worker's container calls
// are serviced by a local docker shim that executes the template command with
// host python3 (offline, deterministic, equivalent to the process runner).
// The real container runtime path is covered by the conformance suite.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/project"
	"sandman/internal/templates"
)

const (
	workflowE2ETemplate        = "python-etl"
	workflowE2EProject         = "python-etl-demo"
	workflowE2EPrimaryPipeline = "transform"
	workflowE2EDevWorker       = "sandman-dev-" + workflowE2EProject
	workflowE2EProdDaemon      = "workflow-prod-daemon"
	workflowE2EProdWorker      = "workflow-prod-worker"
	workflowE2EBudget          = 600 * time.Second
	workflowE2EFakeDigest      = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// workflowFakeDocker is a minimal local docker CLI: version/ps/stats/image
// inspect queries succeed without a daemon, and `docker run` executes the
// requested command on the host with the container mount paths translated to
// their host bind mounts. It is used only to keep the E2E workflow offline
// and deterministic when the template image is not pre-pulled.
const workflowFakeDocker = `#!/usr/bin/env python3
import json
import os
import re
import subprocess
import sys

args = sys.argv[1:]
if not args:
    sys.exit(0)
verb = args[0]
if verb == "version":
    print("fake-docker 1.0")
    sys.exit(0)
if verb in ("ps", "stats"):
    sys.exit(0)
if verb == "image":
    if len(args) >= 2 and args[1] == "inspect":
        print(json.dumps(["python@" + "` + workflowE2EFakeDigest + `"]))
    else:
        print("[]")
    sys.exit(0)
if verb == "inspect":
    print("true")
    sys.exit(0)
if verb in ("kill", "rm", "start", "stop"):
    sys.exit(0)
if verb != "run":
    sys.exit(0)

mounts = {}
env = {}
workdir = "/sandman/out"
stdin_flag = False
value_flags = {
    "--name", "--label", "-v", "--volume", "-e", "--env", "-w", "--workdir",
    "-u", "--user", "--memory", "--cpus", "--memory-reservation", "--gpus",
    "--entrypoint", "--platform", "--network",
}
bool_flags = {"--rm", "-i", "--interactive", "-t", "--tty", "--read-only"}
i = 1
while i < len(args):
    a = args[i]
    if a in bool_flags:
        if a in ("-i", "--interactive"):
            stdin_flag = True
        i += 1
        continue
    if a in value_flags:
        if i + 1 >= len(args):
            sys.stderr.write("fake docker: missing value for " + a + "\n")
            sys.exit(125)
        v = args[i + 1]
        if a in ("-v", "--volume"):
            parts = v.split(":")
            if len(parts) < 2:
                sys.stderr.write("fake docker: bad volume " + v + "\n")
                sys.exit(125)
            mounts[parts[1]] = parts[0]
        elif a in ("-e", "--env"):
            if "=" in v:
                k, val = v.split("=", 1)
                env[k] = val
            else:
                env[v] = os.environ.get(v, "")
        elif a in ("-w", "--workdir"):
            workdir = v
        i += 2
        continue
    if a.startswith("-"):
        sys.stderr.write("fake docker: unsupported option " + a + "\n")
        sys.exit(125)
    break

if i + 1 >= len(args):
    sys.stderr.write("fake docker: missing image or command\n")
    sys.exit(125)
# args[i] is the image; args[i+1:] is the command.
cmd = args[i + 1:]

if mounts:
    pattern = re.compile(
        "(" + "|".join(re.escape(p) for p in sorted(mounts, key=len, reverse=True)) + r")"
        + r"(?=/|$|[^A-Za-z0-9_.-])"
    )
    def translate(s):
        return pattern.sub(lambda m: mounts[m.group(1)], s)
else:
    def translate(s):
        return s

cmd = [translate(x) for x in cmd]
wd = translate(workdir)
child_env = {
    k: v for k, v in os.environ.items()
    if k in ("PATH", "HOME", "LANG", "TMPDIR", "TZ") or k.startswith("LC_")
}
for k, v in env.items():
    child_env[k] = translate(v)
os.makedirs(wd, exist_ok=True)
proc = subprocess.run(cmd, cwd=wd, env=child_env,
                      stdin=None if stdin_flag else subprocess.DEVNULL)
sys.exit(proc.returncode)
`

type workflowSyncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *workflowSyncBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *workflowSyncBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

type workflowPhase struct {
	name    string
	elapsed time.Duration
}

func workflowFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free loopback port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("close loopback probe: %v", err)
	}
	return port
}

func workflowAssertPortFree(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("port %s was not released: %v", addr, err)
	}
	_ = ln.Close()
}

func workflowRunCLI(t *testing.T, dir string, env []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	} else {
		cmd.Env = os.Environ()
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return out.String(), errb.String(), ee.ExitCode()
		}
		t.Fatalf("running %s %v: %v", binPath, args, err)
	}
	return out.String(), errb.String(), 0
}

func workflowMustCLI(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	out, errOut, code := workflowRunCLI(t, dir, env, args...)
	if code != 0 || errOut != "" {
		t.Fatalf("sandman %v exit=%d stderr=%q\nstdout=%s", args, code, errOut, out)
	}
	return out
}

// workflowProcess is a long-lived sandman process (daemon or worker) whose
// stdout/stderr land in a log file so failures can quote them.
type workflowProcess struct {
	t       *testing.T
	name    string
	cmd     *exec.Cmd
	logPath string
	logFile *os.File
	exited  chan struct{}
	mu      sync.Mutex
	waitErr error
}

func startWorkflowProcess(t *testing.T, name, dir string, env []string, logPath string, args ...string) *workflowProcess {
	t.Helper()
	lf, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("%s: create log: %v", name, err)
	}
	cmd := exec.Command(binPath, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = lf
	cmd.Stderr = lf
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		t.Fatalf("%s: start: %v", name, err)
	}
	p := &workflowProcess{
		t:       t,
		name:    name,
		cmd:     cmd,
		logPath: logPath,
		logFile: lf,
		exited:  make(chan struct{}),
	}
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.waitErr = err
		p.mu.Unlock()
		close(p.exited)
	}()
	t.Cleanup(func() {
		p.stopBestEffort()
		_ = lf.Close()
	})
	return p
}

func (p *workflowProcess) isDone() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

func (p *workflowProcess) err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func (p *workflowProcess) logContents() string {
	b, _ := os.ReadFile(p.logPath)
	return string(b)
}

func (p *workflowProcess) stop(sig os.Signal, timeout time.Duration) error {
	if p.isDone() {
		return p.err()
	}
	if err := p.cmd.Process.Signal(sig); err != nil {
		if p.isDone() {
			return p.err()
		}
		return err
	}
	select {
	case <-p.exited:
		return p.err()
	case <-time.After(timeout):
		_ = p.cmd.Process.Kill()
		select {
		case <-p.exited:
		case <-time.After(5 * time.Second):
		}
		return fmt.Errorf("%s did not stop within %s after %v; sent SIGKILL", p.name, timeout, sig)
	}
}

func (p *workflowProcess) stopBestEffort() {
	if p.isDone() || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.exited:
	case <-time.After(10 * time.Second):
		_ = p.cmd.Process.Kill()
		select {
		case <-p.exited:
		case <-time.After(5 * time.Second):
		}
	}
}

// workflowDevProc is the long-running `sandman dev` process. Its stdout is
// line-scanned for the human banner/job notifications the quickstart prints.
type workflowDevProc struct {
	cmd     *exec.Cmd
	lines   chan string
	seen    []string
	stderr  *workflowSyncBuffer
	exited  chan struct{}
	mu      sync.Mutex
	waitErr error
}

func startWorkflowDev(t *testing.T, dir string, env []string, args ...string) *workflowDevProc {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("dev stdout pipe: %v", err)
	}
	stderr := &workflowSyncBuffer{}
	cmd := exec.Command(binPath, append([]string{"dev"}, args...)...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = pw
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		t.Fatalf("start sandman dev: %v", err)
	}
	_ = pw.Close()
	p := &workflowDevProc{
		cmd:    cmd,
		lines:  make(chan string, 256),
		stderr: stderr,
		exited: make(chan struct{}),
	}
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			p.lines <- sc.Text()
		}
		close(p.lines)
		_ = pr.Close()
	}()
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		p.waitErr = err
		p.mu.Unlock()
		close(p.exited)
	}()
	t.Cleanup(func() { p.stopBestEffort() })
	return p
}

func (p *workflowDevProc) isDone() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

func (p *workflowDevProc) err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func (p *workflowDevProc) waitFor(pred func(string) bool, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return "", false
		}
		select {
		case line, ok := <-p.lines:
			if !ok {
				return "", false
			}
			p.seen = append(p.seen, line)
			if pred(line) {
				return line, true
			}
		case <-time.After(remaining):
			return "", false
		}
	}
}

func (p *workflowDevProc) drain(timeout time.Duration) {
	deadline := time.After(timeout)
	for {
		select {
		case line, ok := <-p.lines:
			if !ok {
				return
			}
			p.seen = append(p.seen, line)
		case <-deadline:
			return
		}
	}
}

func (p *workflowDevProc) output() string {
	return strings.Join(p.seen, "\n")
}

func (p *workflowDevProc) stop(sig os.Signal, timeout time.Duration) error {
	if err := p.cmd.Process.Signal(sig); err != nil {
		select {
		case <-p.exited:
			p.drain(time.Second)
			return p.err()
		default:
			return err
		}
	}
	select {
	case <-p.exited:
		p.drain(2 * time.Second)
		return p.err()
	case <-time.After(timeout):
		_ = p.cmd.Process.Kill()
		select {
		case <-p.exited:
		case <-time.After(5 * time.Second):
		}
		p.drain(time.Second)
		return fmt.Errorf("dev did not stop within %s after %v; sent SIGKILL", timeout, sig)
	}
}

func (p *workflowDevProc) stopBestEffort() {
	if p.isDone() || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.exited:
		p.drain(time.Second)
	case <-time.After(10 * time.Second):
		_ = p.cmd.Process.Kill()
		select {
		case <-p.exited:
		case <-time.After(5 * time.Second):
		}
	}
}

func workflowWaitDaemon(t *testing.T, proc *workflowProcess, addr string, timeout time.Duration) *client.Client {
	t.Helper()
	c := client.New(addr)
	deadline := time.Now().Add(timeout)
	for {
		if proc.isDone() {
			t.Fatalf("daemon exited before becoming ready: %v\n%s", proc.err(), proc.logContents())
		}
		if _, err := c.Version(); err == nil {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon at %s did not answer /version within %s\n%s", addr, timeout, proc.logContents())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func workflowWaitHost(t *testing.T, c *client.Client, name string, timeout time.Duration) client.HostInfo {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		hosts, err := c.Hosts()
		if err == nil {
			for _, h := range hosts {
				if h.Name == name {
					return h
				}
			}
			lastErr = fmt.Errorf("host %q not in %v", name, hostNames(hosts))
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker %q did not register within %s: %v", name, timeout, lastErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func hostNames(hosts []client.HostInfo) []string {
	names := make([]string, 0, len(hosts))
	for _, h := range hosts {
		names = append(names, h.Name)
	}
	return names
}

func workflowHasString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func workflowAssertNoSecrets(t *testing.T, label, text string, secrets []string) {
	t.Helper()
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if strings.Contains(text, s) {
			t.Fatalf("%s leaked credential sentinel %q:\n%s", label, s, text)
		}
	}
}

func workflowWaitJobSuccess(t *testing.T, c *client.Client, pipeline string, timeout time.Duration, procs ...*workflowProcess) client.Job {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []client.Job
	for {
		for _, p := range procs {
			if p != nil && p.isDone() {
				t.Fatalf("%s exited while waiting for job %s: %v\n%s", p.name, pipeline, p.err(), p.logContents())
			}
		}
		jobs, err := c.ListJobsFiltered(client.JobFilter{Pipeline: pipeline})
		if err == nil {
			last = jobs
			for _, j := range jobs {
				if !isTerminalJob(j.State) {
					continue
				}
				if j.State != "success" {
					t.Fatalf("job %s %s ended in state %s: %s", j.ID, j.Pipeline, j.State, j.Reason)
				}
				return j
			}
		}
		if time.Now().After(deadline) {
			var b strings.Builder
			for _, p := range procs {
				if p != nil {
					fmt.Fprintf(&b, "\n--- %s ---\n%s", p.name, p.logContents())
				}
			}
			t.Fatalf("job for pipeline %s did not succeed within %s (last jobs=%+v, err=%v)%s",
				pipeline, timeout, last, err, b.String())
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func TestWorkflowE2EEmptyDirToDistributedPipeline(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to execute the template transform through the local docker shim")
	}

	// Non-project scratch and sentinel host environment. Nothing below may
	// touch the sentinel host state or write into HOME.
	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	hostStateSentinel := filepath.Join(t.TempDir(), "host-state")
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(workflowFakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		sentinelUser   = "workflow-sentinel-user"
		sentinelPass   = "workflow-sentinel-password-value"
		sentinelToken  = "workflow-sentinel-old-worker-token"
		globalUser     = "workflow-global-env-user"
		globalPassword = "workflow-global-env-password"
	)
	secrets := []string{sentinelUser, sentinelPass, sentinelToken, globalUser, globalPassword}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("SANDMAN_STATE", hostStateSentinel)
	t.Setenv("SANDMAN_ADDR", "127.0.0.1:1")
	t.Setenv("SANDMAN_AUTH_USER", sentinelUser)
	t.Setenv("SANDMAN_AUTH_PASSWORD", sentinelPass)
	t.Setenv("SANDMAN_WORKER_TOKEN", sentinelToken)

	// Context commands ignore ambient SANDMAN_ADDR and SANDMAN_AUTH_*;
	// ambient values here make that non-leakage observable.
	contextEnv := cleanSandmanEnv(
		"SANDMAN_ADDR=127.0.0.1:1",
		"SANDMAN_AUTH_USER="+globalUser,
		"SANDMAN_AUTH_PASSWORD="+globalPassword,
		"SANDMAN_WORKER_TOKEN="+sentinelToken,
	)
	// Data-plane commands addressed explicitly to a control plane get a
	// clean SANDMAN_* environment (PATH/HOME still point at the test scratch).
	dataEnv := cleanSandmanEnv()

	devPort := workflowFreePort(t)
	prodPort := workflowFreePort(t)
	for prodPort == devPort {
		prodPort = workflowFreePort(t)
	}
	devAddr := fmt.Sprintf("127.0.0.1:%d", devPort)
	prodAddr := fmt.Sprintf("127.0.0.1:%d", prodPort)

	// The quickstart timer starts immediately before `init`.
	timerStart := time.Now()
	phaseStart := timerStart
	var phases []workflowPhase
	recordPhase := func(name string) {
		now := time.Now()
		elapsed := now.Sub(phaseStart)
		phases = append(phases, workflowPhase{name: name, elapsed: elapsed})
		t.Logf("phase %-62s %s", name+":", elapsed.Round(time.Millisecond))
		phaseStart = now
	}

	// ---- Phase 1: init + validate (offline quickstart steps 1) ----
	out, errOut, code := workflowRunCLI(t, root, nil, "init", workflowE2ETemplate, workflowE2EProject)
	if code != 0 || errOut != "" {
		t.Fatalf("init exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if !strings.Contains(out, "Initialized python-etl project python-etl-demo") ||
		!strings.Contains(out, "sandman dev --once") {
		t.Fatalf("init output missing expected project/next-step lines:\n%s", out)
	}
	projectDir := filepath.Join(root, workflowE2EProject)

	// Verify the seeded sample, manifest mapping/checksum, and seeded
	// contexts (dev only, prod commented).
	samplePath := filepath.Join(projectDir, "data", "orders.csv")
	sampleBytes, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatalf("read seeded sample: %v", err)
	}
	if !bytes.Contains(sampleBytes, []byte("order_id,customer,amount,status")) ||
		bytes.Contains(sampleBytes, []byte("\r")) {
		t.Fatalf("unexpected seeded sample bytes:\n%s", sampleBytes)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(projectDir, ".sandman", "template.json"))
	if err != nil {
		t.Fatalf("read template manifest: %v", err)
	}
	manifest, err := templates.ParseManifest(manifestBytes)
	if err != nil {
		t.Fatalf("parse template manifest: %v", err)
	}
	if manifest.Template != workflowE2ETemplate || manifest.Project != workflowE2EProject ||
		manifest.PrimaryPipeline != workflowE2EPrimaryPipeline {
		t.Fatalf("manifest header = %+v", manifest)
	}
	if len(manifest.SampleData) != 1 || manifest.SampleData[0].Repo != "raw" ||
		manifest.SampleData[0].Branch != "master" || manifest.SampleData[0].Dir != "data" {
		t.Fatalf("manifest sampleData = %+v", manifest.SampleData)
	}
	if got := manifest.Files["data/orders.csv"].SHA256; got != templates.SHA256Hex(sampleBytes) {
		t.Fatalf("data/orders.csv manifest sha256 = %q, want %q", got, templates.SHA256Hex(sampleBytes))
	}
	seededContexts, err := os.ReadFile(filepath.Join(projectDir, ".sandman", "contexts.yaml"))
	if err != nil {
		t.Fatalf("read seeded contexts: %v", err)
	}
	if !strings.Contains(string(seededContexts), "127.0.0.1:14242") ||
		!strings.Contains(string(seededContexts), "  # prod:") {
		t.Fatalf("seeded contexts.yaml unexpected:\n%s", seededContexts)
	}

	out, errOut, code = workflowRunCLI(t, projectDir, nil, "validate", "sandman.yaml")
	if code != 0 || errOut != "" || !strings.Contains(out, "ok: sandman.yaml") {
		t.Fatalf("validate exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	recordPhase("init + validate")

	// Save immutable project file snapshots for post-run leakage checks.
	managedSnapshot := map[string][]byte{}
	for _, rel := range []string{"sandman.yaml", "README.md", ".gitignore", "data/orders.csv", ".sandman/template.json"} {
		b, err := os.ReadFile(filepath.Join(projectDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		managedSnapshot[rel] = b
	}

	// ---- Phase 2: user-owned contexts (isolated loopback dev + prod) ----
	contextsPath := filepath.Join(projectDir, ".sandman", "contexts.yaml")
	contextsYAML := fmt.Sprintf(`apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: %s
    project: %s
  prod:
    address: %s
    project: %s
`, devAddr, workflowE2EProject, prodAddr, workflowE2EProject)
	if err := os.WriteFile(contextsPath, []byte(contextsYAML), 0o644); err != nil {
		t.Fatalf("write contexts file: %v", err)
	}
	recordPhase("contexts (dev + prod loopback ports)")

	// ---- Phase 3: local dev (quickstart steps 2/3) ----
	// Start the long-running dev loop; sample bootstrap, apply, and the
	// placed primary pipeline job run in the isolated local daemon+worker.
	// Inherit the sentinel environment so the test also proves dev strips it
	// from its children and leaves host state alone.
	dev := startWorkflowDev(t, projectDir, nil)
	jobLine, ok := dev.waitFor(func(line string) bool {
		return strings.HasPrefix(line, "job ") && strings.Contains(line, " transform success ")
	}, 90*time.Second)
	if !ok {
		t.Fatalf("dev did not report a successful sample job within 90s\nstdout:\n%s\nstderr:\n%s",
			dev.output(), dev.stderr.String())
	}
	for _, want := range []string{
		"project: " + workflowE2EProject + " (" + projectDir + ")",
		"context: dev (" + devAddr + ")",
		"dashboard: http://" + devAddr + "/",
		"state: " + filepath.Join(projectDir, ".sandman", "dev", "state"),
		"worker: " + workflowE2EDevWorker + " labels=cpu",
		"primary pipeline: " + workflowE2EPrimaryPipeline,
		"bootstrap: published=1",
		"applied: ",
	} {
		found := false
		for _, line := range dev.seen {
			if strings.HasPrefix(line, want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("dev output missing %q\nstdout:\n%s\nstderr:\n%s", want, dev.output(), dev.stderr.String())
		}
	}
	for _, line := range dev.seen {
		if strings.HasPrefix(line, "warning:") {
			t.Fatalf("dev printed unexpected contexts port warning: %s", line)
		}
	}
	fieldOut := ""
	for _, f := range strings.Fields(jobLine) {
		if strings.HasPrefix(f, "output=") {
			fieldOut = strings.TrimPrefix(f, "output=")
		}
	}
	devJob := jobLineFields(jobLine)
	if devJob == "" || fieldOut == "" {
		t.Fatalf("dev job line missing id/output: %q", jobLine)
	}
	devClient := client.New(devAddr)

	// Verify dev children are real local daemon/worker processes and the
	// dev context selected its own loopback control plane.
	devRunDir := filepath.Join(projectDir, ".sandman", "dev")
	var sess devSession
	if err := devReadJSON(filepath.Join(devRunDir, "run", "session.json"), &sess); err != nil {
		t.Fatalf("read dev session: %v", err)
	}
	if sess.DaemonPID <= 0 || sess.WorkerPID <= 0 || sess.DaemonPort != devPort || sess.WorkerPort <= 0 {
		t.Fatalf("dev session = %+v", sess)
	}
	if !devProcessAlive(sess.DaemonPID) || !devProcessAlive(sess.WorkerPID) {
		t.Fatalf("dev children not alive: daemon=%d worker=%d", sess.DaemonPID, sess.WorkerPID)
	}
	devHosts, err := devClient.Hosts()
	if err != nil {
		t.Fatalf("dev hosts: %v", err)
	}
	if len(devHosts) != 1 || devHosts[0].Name != workflowE2EDevWorker ||
		!workflowHasString(devHosts[0].Labels, "cpu") {
		t.Fatalf("dev hosts = %+v", devHosts)
	}
	devManifest, err := devClient.GetJobManifest(devJob)
	if err != nil {
		t.Fatalf("dev job manifest: %v", err)
	}
	if devManifest.Worker.Identity != workflowE2EDevWorker || devManifest.Worker.Kind != "worker" ||
		!workflowHasString(devManifest.Worker.Labels, "cpu") {
		t.Fatalf("dev job worker attribution = %+v, want %s worker cpu", devManifest.Worker, workflowE2EDevWorker)
	}
	if devManifest.ImageDigest == nil || *devManifest.ImageDigest != workflowE2EFakeDigest {
		t.Fatalf("dev job image digest = %v, want %s", devManifest.ImageDigest, workflowE2EFakeDigest)
	}

	// Local `plan`/`status --context dev` select the dev daemon and report
	// in-sync; ambient SANDMAN_ADDR/AUTH are ignored and never echoed.
	out, errOut, code = workflowRunCLI(t, projectDir, contextEnv,
		"plan", "sandman.yaml", "--context", "dev", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("plan --context dev exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "plan --context dev", out+errOut, secrets)
	var devPlan project.Plan
	if err := json.Unmarshal([]byte(out), &devPlan); err != nil {
		t.Fatalf("decode dev plan: %v\n%s", err, out)
	}
	if devPlan.Context == nil || devPlan.Context.Name != "dev" || devPlan.Context.Address != devAddr ||
		devPlan.Context.Project != workflowE2EProject || devPlan.Context.AuthConfigured ||
		devPlan.Context.AuthSource != "none" {
		t.Fatalf("dev plan context = %+v", devPlan.Context)
	}
	if !devPlan.NoChanges {
		t.Fatalf("dev plan expected no changes after dev apply: %+v", devPlan)
	}

	out, errOut, code = workflowRunCLI(t, projectDir, contextEnv,
		"status", "sandman.yaml", "--context", "dev", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("status --context dev exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "status --context dev", out+errOut, secrets)
	var devStatus project.StatusReport
	if err := json.Unmarshal([]byte(out), &devStatus); err != nil {
		t.Fatalf("decode dev status: %v\n%s", err, out)
	}
	if devStatus.Context == nil || devStatus.Context.Name != "dev" || devStatus.Context.Address != devAddr ||
		devStatus.Project != workflowE2EProject {
		t.Fatalf("dev status context = %+v", devStatus.Context)
	}
	if devStatus.Status != project.StatusInSync {
		t.Fatalf("dev status = %q, want %s: %+v", devStatus.Status, project.StatusInSync, devStatus)
	}
	if len(devStatus.Pipelines) != 1 || devStatus.Pipelines[0].Name != workflowE2EPrimaryPipeline ||
		!devStatus.Pipelines[0].Deployed {
		t.Fatalf("dev status pipelines = %+v", devStatus.Pipelines)
	}

	// Local artifacts via CLI, byte-for-byte retained for comparison with
	// the distributed run.
	localLS := workflowMustCLI(t, projectDir, dataEnv, "ls", workflowE2EPrimaryPipeline+"@master", "--addr", devAddr)
	for _, want := range []string{"clean.csv", "summary.json"} {
		if !strings.Contains(localLS, want) {
			t.Fatalf("local ls missing %q:\n%s", want, localLS)
		}
	}
	localSummary := workflowMustCLI(t, projectDir, dataEnv,
		"get", workflowE2EPrimaryPipeline+"@master:summary.json", "--addr", devAddr)
	localClean := workflowMustCLI(t, projectDir, dataEnv,
		"get", workflowE2EPrimaryPipeline+"@master:clean.csv", "--addr", devAddr)
	assertSampleOutput(t, "local", localSummary, localClean)

	// `logs` is a valid (possibly empty — the template transform prints
	// nothing) job-log read; the dev daemon/worker logs record execution.
	localLogs := workflowMustCLI(t, projectDir, dataEnv, "logs", "--job", devJob, "--addr", devAddr)
	workflowAssertNoSecrets(t, "local job logs", localLogs, secrets)
	devLogsDir := filepath.Join(devRunDir, "logs")
	for _, name := range []string{"dev.log", "daemon.log", "worker.log"} {
		b, err := os.ReadFile(filepath.Join(devLogsDir, name))
		if err != nil {
			t.Fatalf("read dev %s: %v", name, err)
		}
		if len(bytes.TrimSpace(b)) == 0 {
			t.Fatalf("dev %s is empty", name)
		}
		workflowAssertNoSecrets(t, "dev "+name, string(b), secrets)
	}
	workerLog, _ := os.ReadFile(filepath.Join(devLogsDir, "worker.log"))
	if !strings.Contains(string(workerLog), workflowE2EDevWorker) {
		t.Fatalf("dev worker.log does not name %s:\n%s", workflowE2EDevWorker, workerLog)
	}

	// Ctrl-C: clean stop, exit 130, lock/session removed, state/logs kept,
	// child processes gone, both ports released, project/contexts untouched.
	if err := dev.stop(os.Interrupt, 20*time.Second); err != nil {
		var exitCode int
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			t.Fatalf("stop dev: %v\nstdout:\n%s\nstderr:\n%s", err, dev.output(), dev.stderr.String())
		}
		if exitCode != 130 {
			t.Fatalf("dev SIGINT exit = %d, want 130\nstdout:\n%s\nstderr:\n%s", exitCode, dev.output(), dev.stderr.String())
		}
	} else {
		t.Fatalf("dev SIGINT exited 0, want 130\nstdout:\n%s", dev.output())
	}
	stoppedLine := ""
	for _, line := range dev.seen {
		if strings.HasPrefix(line, "stopped: ") {
			stoppedLine = line
		}
	}
	if stoppedLine != "stopped: SIGINT; cleanup daemonStopped=true workerStopped=true stateRemoved=false" {
		t.Fatalf("dev stopped line = %q\nstdout:\n%s", stoppedLine, dev.output())
	}
	if devProcessAlive(sess.DaemonPID) || devProcessAlive(sess.WorkerPID) {
		t.Fatalf("dev children survived SIGINT: daemon=%d worker=%d", sess.DaemonPID, sess.WorkerPID)
	}
	workflowAssertPortFree(t, devAddr)
	workflowAssertPortFree(t, fmt.Sprintf("127.0.0.1:%d", sess.WorkerPort))
	if _, err := devClient.Version(); err == nil {
		t.Fatal("dev daemon still answers after clean stop")
	}
	for _, gone := range []string{"run/lock", "run/session.json"} {
		if _, err := os.Stat(filepath.Join(devRunDir, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Fatalf("dev %s still exists after clean stop: %v", gone, err)
		}
	}
	for _, kept := range []string{"state", "logs/dev.log", "logs/daemon.log", "logs/worker.log", "bootstrap.json"} {
		if _, err := os.Stat(filepath.Join(devRunDir, filepath.FromSlash(kept))); err != nil {
			t.Fatalf("dev %s missing after clean stop: %v", kept, err)
		}
	}
	recordPhase("dev local execution + local artifact/log/status + clean stop")

	// ---- Phase 4: second distributed control plane + worker ----
	prodRunDir := t.TempDir()
	prodState := filepath.Join(prodRunDir, "state")
	prodDaemonLog := filepath.Join(prodRunDir, "daemon.log")
	prodWorkerLog := filepath.Join(prodRunDir, "worker.log")
	prodDaemon := startWorkflowProcess(t, "prod-daemon", projectDir, dataEnv, prodDaemonLog,
		"daemon", "-name", workflowE2EProdDaemon, "-port", strconv.Itoa(prodPort),
		"-state", prodState, "-runner", "process", "-bind", "127.0.0.1", "-no-mdns")
	prodClient := workflowWaitDaemon(t, prodDaemon, prodAddr, 20*time.Second)
	if _, err := os.Stat(prodState); err != nil {
		t.Fatalf("prod daemon did not create isolated state: %v", err)
	}

	prodWorker := startWorkflowProcess(t, "prod-worker", projectDir, dataEnv, prodWorkerLog,
		"worker", "-control", "http://"+prodAddr, "-name", workflowE2EProdWorker,
		"-port", "0", "-label", "cpu")
	prodHost := workflowWaitHost(t, prodClient, workflowE2EProdWorker, 20*time.Second)
	if !workflowHasString(prodHost.Labels, "cpu") || !strings.HasPrefix(prodHost.Addr, "127.0.0.1:") {
		t.Fatalf("prod worker host = %+v", prodHost)
	}
	prodHosts, err := prodClient.Hosts()
	if err != nil {
		t.Fatalf("prod hosts: %v", err)
	}
	if len(prodHosts) != 1 || prodHosts[0].Name != workflowE2EProdWorker {
		t.Fatalf("prod hosts = %+v, want only %s", prodHosts, workflowE2EProdWorker)
	}

	// Fresh prod control plane: no repos/pipelines/jobs yet.
	if repos, err := prodClient.ListRepos(); err != nil || len(repos) != 0 {
		t.Fatalf("fresh prod repos = %+v err=%v", repos, err)
	}
	if pipes, err := prodClient.ListPipelines(); err != nil || len(pipes) != 0 {
		t.Fatalf("fresh prod pipelines = %+v err=%v", pipes, err)
	}
	if jobs, err := prodClient.ListJobsFiltered(client.JobFilter{}); err != nil || len(jobs) != 0 {
		t.Fatalf("fresh prod jobs = %+v err=%v", jobs, err)
	}
	recordPhase("second distributed control plane + worker")

	// ---- Phase 5: plan/apply --context prod (quickstart steps 4) ----
	out, errOut, code = workflowRunCLI(t, projectDir, contextEnv,
		"plan", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("plan --context prod exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "plan --context prod", out+errOut, secrets)
	var prodPlan project.Plan
	if err := json.Unmarshal([]byte(out), &prodPlan); err != nil {
		t.Fatalf("decode prod plan: %v\n%s", err, out)
	}
	if prodPlan.Context == nil || prodPlan.Context.Name != "prod" || prodPlan.Context.Address != prodAddr ||
		prodPlan.Context.Project != workflowE2EProject || prodPlan.Context.AuthSource != "none" {
		t.Fatalf("prod plan context = %+v", prodPlan.Context)
	}
	if prodPlan.NoChanges || len(prodPlan.NewRepos) != 1 || prodPlan.NewRepos[0] != "raw" ||
		len(prodPlan.Pipelines) != 1 || prodPlan.Pipelines[0].Name != workflowE2EPrimaryPipeline ||
		prodPlan.Pipelines[0].Action != project.ActionCreate {
		t.Fatalf("prod plan = %+v", prodPlan)
	}
	// Plan is read-only; the prod plane is still empty.
	if repos, _ := prodClient.ListRepos(); len(repos) != 0 {
		t.Fatalf("plan mutated prod repos: %+v", repos)
	}

	out, errOut, code = workflowRunCLI(t, projectDir, contextEnv,
		"apply", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("apply --context prod exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "apply --context prod", out+errOut, secrets)
	var prodApply project.ApplyResult
	if err := json.Unmarshal([]byte(out), &prodApply); err != nil {
		t.Fatalf("decode prod apply: %v\n%s", err, out)
	}
	if prodApply.Context == nil || prodApply.Context.Name != "prod" || prodApply.Context.Address != prodAddr ||
		prodApply.Project != workflowE2EProject {
		t.Fatalf("prod apply context = %+v", prodApply.Context)
	}
	if prodApply.NoChanges || prodApply.TransactionID == "" ||
		len(prodApply.CreatedRepos) != 1 || prodApply.CreatedRepos[0] != "raw" ||
		len(prodApply.CreatedPipelines) != 1 || prodApply.CreatedPipelines[0].Name != workflowE2EPrimaryPipeline {
		t.Fatalf("prod apply = %+v", prodApply)
	}
	repos, err := prodClient.ListRepos()
	if err != nil || len(repos) != 2 {
		t.Fatalf("prod repos after apply = %+v err=%v", repos, err)
	}
	repoNames := make([]string, 0, len(repos))
	for _, r := range repos {
		repoNames = append(repoNames, r.Name)
	}
	if !workflowContainsString(repoNames, "raw") || !workflowContainsString(repoNames, workflowE2EPrimaryPipeline) {
		t.Fatalf("prod repos after apply = %v, want raw and %s", repoNames, workflowE2EPrimaryPipeline)
	}
	pipes, err := prodClient.ListPipelines()
	if err != nil || len(pipes) != 1 || pipes[0].Name != workflowE2EPrimaryPipeline ||
		pipes[0].Version != 1 || pipes[0].Placement != "cpu" {
		t.Fatalf("prod pipelines after apply = %+v err=%v", pipes, err)
	}
	// Apply never uploads sample data: raw exists with no branch/commits
	// and no job has been triggered yet.
	if branches, err := prodClient.ListBranches("raw"); err != nil || len(branches) != 0 {
		t.Fatalf("prod raw branches before explicit put = %+v err=%v", branches, err)
	}
	if jobs, err := prodClient.ListJobsFiltered(client.JobFilter{}); err != nil || len(jobs) != 0 {
		t.Fatalf("prod jobs before explicit put = %+v err=%v", jobs, err)
	}
	recordPhase("plan + apply --context prod")

	// ---- Phase 6: explicit sample put, remote execution, verification ----
	// Quickstart step 5: publish sample input explicitly (never implicit).
	putOut := workflowMustCLI(t, projectDir, dataEnv,
		"put", "data/orders.csv", "raw@master:orders.csv", "--addr", prodAddr)
	workflowAssertNoSecrets(t, "put", putOut, secrets)
	prodJob := workflowWaitJobSuccess(t, prodClient, workflowE2EPrimaryPipeline, 60*time.Second, prodDaemon, prodWorker)
	if prodJob.ID == "" || prodJob.OutputCommit == "" || prodJob.State != "success" {
		t.Fatalf("prod job = %+v", prodJob)
	}
	rawHead, err := prodClient.HeadCommit("raw", "master")
	if err != nil {
		t.Fatalf("prod raw head: %v", err)
	}
	if !workflowContainsString(prodJob.InputCommits, rawHead.ID) {
		t.Fatalf("prod job inputCommits=%v does not include raw head %s", prodJob.InputCommits, rawHead.ID)
	}

	// Remote artifacts are byte-identical to the local dev artifacts.
	prodLS := workflowMustCLI(t, projectDir, dataEnv,
		"ls", workflowE2EPrimaryPipeline+"@master", "--addr", prodAddr)
	for _, want := range []string{"clean.csv", "summary.json"} {
		if !strings.Contains(prodLS, want) {
			t.Fatalf("prod ls missing %q:\n%s", want, prodLS)
		}
	}
	prodSummary := workflowMustCLI(t, projectDir, dataEnv,
		"get", workflowE2EPrimaryPipeline+"@master:summary.json", "--addr", prodAddr)
	prodClean := workflowMustCLI(t, projectDir, dataEnv,
		"get", workflowE2EPrimaryPipeline+"@master:clean.csv", "--addr", prodAddr)
	assertSampleOutput(t, "prod", prodSummary, prodClean)
	if prodSummary != localSummary || prodClean != localClean {
		t.Fatalf("distributed output differs from local dev output\nlocal summary=%q\nprod summary=%q\nlocal clean=%q\nprod clean=%q",
			localSummary, prodSummary, localClean, prodClean)
	}

	// Logs: the CLI job-log read succeeds for the remote job, and the
	// second plane's daemon/worker logs record the execution without
	// credential leakage.
	prodLogs := workflowMustCLI(t, projectDir, dataEnv, "logs", prodJob.ID, "--addr", prodAddr)
	workflowAssertNoSecrets(t, "prod job logs", prodLogs, secrets)
	t.Logf("job logs: local=%q prod=%q", localLogs, prodLogs)

	// Status --context prod reports in-sync on the second plane only.
	out, errOut, code = workflowRunCLI(t, projectDir, contextEnv,
		"status", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("status --context prod exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "status --context prod", out+errOut, secrets)
	var prodStatus project.StatusReport
	if err := json.Unmarshal([]byte(out), &prodStatus); err != nil {
		t.Fatalf("decode prod status: %v\n%s", err, out)
	}
	if prodStatus.Context == nil || prodStatus.Context.Name != "prod" || prodStatus.Context.Address != prodAddr ||
		prodStatus.Project != workflowE2EProject {
		t.Fatalf("prod status context = %+v", prodStatus.Context)
	}
	if prodStatus.Status != project.StatusInSync {
		t.Fatalf("prod status = %q, want %s: %+v", prodStatus.Status, project.StatusInSync, prodStatus)
	}
	if len(prodStatus.Pipelines) != 1 || prodStatus.Pipelines[0].Name != workflowE2EPrimaryPipeline ||
		!prodStatus.Pipelines[0].Deployed || prodStatus.Jobs.Failed != 0 {
		t.Fatalf("prod status pipelines/jobs = %+v / %+v", prodStatus.Pipelines, prodStatus.Jobs)
	}
	humanStatus := workflowMustCLI(t, projectDir, contextEnv,
		"status", "sandman.yaml", "--context", "prod")
	if !strings.Contains(humanStatus, "status: in-sync") ||
		!strings.Contains(humanStatus, "context: prod ("+prodAddr+")") {
		t.Fatalf("human status --context prod missing in-sync/context line:\n%s", humanStatus)
	}

	// The job ran on the second control plane's registered worker, not on
	// dev's worker and not on the prod daemon's local runner.
	prodManifest, err := prodClient.GetJobManifest(prodJob.ID)
	if err != nil {
		t.Fatalf("prod job manifest: %v", err)
	}
	if prodManifest.Worker.Identity != workflowE2EProdWorker || prodManifest.Worker.Kind != "worker" ||
		!workflowHasString(prodManifest.Worker.Labels, "cpu") {
		t.Fatalf("prod job worker attribution = %+v, want %s worker cpu", prodManifest.Worker, workflowE2EProdWorker)
	}
	if prodManifest.Worker.Identity == workflowE2EDevWorker || prodManifest.Worker.Identity == workflowE2EProdDaemon {
		t.Fatalf("prod job attributed to wrong participant: %+v", prodManifest.Worker)
	}
	if prodManifest.ImageDigest == nil || *prodManifest.ImageDigest != workflowE2EFakeDigest {
		t.Fatalf("prod job image digest = %v, want %s", prodManifest.ImageDigest, workflowE2EFakeDigest)
	}
	if prodManifest.State != "success" || prodManifest.OutputCommit != prodJob.OutputCommit {
		t.Fatalf("prod manifest state/output = %q/%q, job = %+v", prodManifest.State, prodManifest.OutputCommit, prodJob)
	}

	// Second apply is a no-op: no new job/commit/output, same transactions.
	beforeJobs, _ := prodClient.ListJobsFiltered(client.JobFilter{})
	beforeTransform, err := prodClient.HeadCommit(workflowE2EPrimaryPipeline, "master")
	if err != nil {
		t.Fatalf("prod transform head before no-op apply: %v", err)
	}
	out, errOut, code = workflowRunCLI(t, projectDir, contextEnv,
		"apply", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("second apply --context prod exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	var noopApply project.ApplyResult
	if err := json.Unmarshal([]byte(out), &noopApply); err != nil {
		t.Fatalf("decode no-op apply: %v\n%s", err, out)
	}
	if !noopApply.NoChanges || len(noopApply.CreatedRepos) != 0 || len(noopApply.CreatedPipelines) != 0 ||
		len(noopApply.UpdatedPipelines) != 0 || noopApply.Context == nil ||
		noopApply.Context.Name != "prod" || noopApply.Context.Address != prodAddr {
		t.Fatalf("second apply not a no-op: %+v", noopApply)
	}
	afterJobs, _ := prodClient.ListJobsFiltered(client.JobFilter{})
	afterTransform, err := prodClient.HeadCommit(workflowE2EPrimaryPipeline, "master")
	if err != nil {
		t.Fatalf("prod transform head after no-op apply: %v", err)
	}
	if len(afterJobs) != len(beforeJobs) || afterTransform.ID != beforeTransform.ID {
		t.Fatalf("no-op apply changed state: jobs %d->%d transform %s->%s",
			len(beforeJobs), len(afterJobs), beforeTransform.ID, afterTransform.ID)
	}
	recordPhase("publish + remote job + artifacts/logs/status + no-op apply")

	// ---- Phase 7: clean stop second plane and isolation/leakage checks ----
	if err := prodWorker.stop(syscall.SIGTERM, 15*time.Second); err != nil {
		t.Fatalf("stop prod worker: %v\n%s", err, prodWorker.logContents())
	}
	if err := prodDaemon.stop(syscall.SIGTERM, 20*time.Second); err != nil {
		t.Fatalf("stop prod daemon: %v\n%s", err, prodDaemon.logContents())
	}
	if devProcessAlive(prodWorker.cmd.Process.Pid) || devProcessAlive(prodDaemon.cmd.Process.Pid) {
		t.Fatalf("prod processes survived stop: worker=%d daemon=%d",
			prodWorker.cmd.Process.Pid, prodDaemon.cmd.Process.Pid)
	}
	workflowAssertPortFree(t, prodAddr)
	workflowAssertPortFree(t, prodHost.Addr)
	if _, err := prodClient.Version(); err == nil {
		t.Fatal("prod daemon still answers after clean stop")
	}
	if _, err := devClient.Version(); err == nil {
		t.Fatal("dev daemon still answers at the end of the workflow")
	}

	for _, item := range []struct {
		label string
		text  string
	}{
		{"prod daemon.log", prodDaemon.logContents()},
		{"prod worker.log", prodWorker.logContents()},
	} {
		if len(bytes.TrimSpace([]byte(item.text))) == 0 {
			t.Fatalf("%s is empty", item.label)
		}
		workflowAssertNoSecrets(t, item.label, item.text, secrets)
	}
	if !strings.Contains(prodWorker.logContents(), workflowE2EProdWorker) {
		t.Fatalf("prod worker.log does not name %s:\n%s", workflowE2EProdWorker, prodWorker.logContents())
	}

	// Contexts file is read-only to every command: it still holds exactly
	// the test's loopback dev/prod definitions (no secret values).
	finalContexts, err := os.ReadFile(contextsPath)
	if err != nil {
		t.Fatalf("read final contexts: %v", err)
	}
	if string(finalContexts) != contextsYAML {
		t.Fatalf("contexts.yaml was rewritten:\n%s", finalContexts)
	}
	workflowAssertNoSecrets(t, "contexts.yaml", string(finalContexts), secrets)

	// init-managed/seeded project files are intact; data/ holds only the
	// seeded sample files (no watch journal leaked into data/).
	for rel, want := range managedSnapshot {
		got, err := os.ReadFile(filepath.Join(projectDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read project file %s: %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("project file %s changed during workflow", rel)
		}
	}
	dataEntries, err := os.ReadDir(filepath.Join(projectDir, "data"))
	if err != nil {
		t.Fatalf("read data dir: %v", err)
	}
	if len(dataEntries) != 2 || dataEntries[0].Name() != "orders" || dataEntries[1].Name() != "orders.csv" {
		t.Fatalf("data/ contains unexpected files: %v", dataEntries)
	}
	monthlyEntries, err := os.ReadDir(filepath.Join(projectDir, "data", "orders"))
	if err != nil {
		t.Fatalf("read data/orders dir: %v", err)
	}
	var monthlyNames []string
	for _, entry := range monthlyEntries {
		monthlyNames = append(monthlyNames, entry.Name())
	}
	if strings.Join(monthlyNames, ",") != "april.csv,february.csv,january.csv,march.csv" {
		t.Fatalf("data/orders contains unexpected files: %v", monthlyNames)
	}
	if _, err := os.ReadDir(filepath.Join(devRunDir, "watch")); err != nil {
		t.Fatalf("dev watch dir missing: %v", err)
	}

	// Host-global state and HOME were never touched; prod state stayed in
	// its own temp directory outside the project.
	if _, err := os.Stat(hostStateSentinel); !os.IsNotExist(err) {
		t.Fatalf("workflow created host-global sentinel state %s: %v", hostStateSentinel, err)
	}
	homeEntries, err := os.ReadDir(home)
	if err != nil {
		t.Fatalf("read HOME: %v", err)
	}
	if len(homeEntries) != 0 {
		t.Fatalf("workflow wrote into HOME: %v", homeEntries)
	}
	relProd, err := filepath.Rel(projectDir, prodState)
	if err != nil || !strings.HasPrefix(relProd, "..") {
		t.Fatalf("prod state %s is inside project dir %s (rel=%q err=%v)", prodState, projectDir, relProd, err)
	}
	if _, err := os.Stat(prodState); err != nil {
		t.Fatalf("prod state missing: %v", err)
	}
	recordPhase("cleanup + isolation checks")

	total := time.Since(timerStart)
	var summary []string
	for _, p := range phases {
		summary = append(summary, fmt.Sprintf("%s=%s", p.name, p.elapsed.Round(time.Millisecond)))
	}
	t.Logf("workflow E2E total: %s (%s)", total.Round(time.Millisecond), strings.Join(summary, ", "))
	if total > workflowE2EBudget {
		t.Fatalf("workflow E2E exceeded the %s quickstart budget: total %s; phases: %s",
			workflowE2EBudget, total.Round(time.Millisecond), strings.Join(summary, ", "))
	}
}

func jobLineFields(line string) string {
	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != "job" {
		return ""
	}
	return fields[1]
}

func workflowContainsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func assertSampleOutput(t *testing.T, label, summaryText, cleanText string) {
	t.Helper()
	var summary struct {
		InputFiles  int     `json:"inputFiles"`
		RowsRead    int     `json:"rowsRead"`
		RowsWritten int     `json:"rowsWritten"`
		TotalAmount float64 `json:"totalAmount"`
	}
	if err := json.Unmarshal([]byte(summaryText), &summary); err != nil {
		t.Fatalf("%s summary.json is not JSON: %v\n%s", label, err, summaryText)
	}
	if summary.InputFiles != 1 || summary.RowsRead != 5 || summary.RowsWritten != 4 || summary.TotalAmount != 272.5 {
		t.Fatalf("%s summary = %+v, want inputFiles=1 rowsRead=5 rowsWritten=4 totalAmount=272.5", label, summary)
	}
	lines := strings.Split(strings.TrimRight(cleanText, "\n"), "\n")
	if len(lines) != 5 || lines[0] != "order_id,customer,amount,status" {
		t.Fatalf("%s clean.csv lines = %d: %q", label, len(lines), lines)
	}
	if strings.Contains(cleanText, "cancelled") || strings.Contains(cleanText, "1004") {
		t.Fatalf("%s clean.csv kept cancelled order:\n%s", label, cleanText)
	}
	for _, want := range []string{
		"1001,acme,125.50,paid",
		"1002,globex,89.00,pending",
		"1003,initech,42.75,paid",
		"1005,hooli,15.25,paid",
	} {
		if !strings.Contains(cleanText, want) {
			t.Fatalf("%s clean.csv missing %q:\n%s", label, want, cleanText)
		}
	}
}
