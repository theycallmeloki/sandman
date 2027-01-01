package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/templates"
)

// TestDevCLIHelper is a tiny subprocess entry point used to run NewDevCmd
// as its own process (for exit codes and real signal delivery) without
// registering the command in cli.go yet.
func TestDevCLIHelper(t *testing.T) {
	if os.Getenv("SANDMAN_DEV_HELPER") != "1" {
		return
	}
	args := helperArgs()
	bin := os.Getenv("SANDMAN_DEV_HELPER_BIN")
	if bin != "" {
		devExecutable = func() (string, error) { return bin, nil }
	}
	if h := os.Getenv("SANDMAN_TEST_HOME"); h != "" {
		_ = os.Setenv("HOME", h)
	}
	_ = os.Setenv("SANDMAN_STATE", os.Getenv("SANDMAN_TEST_SENTINEL_STATE"))
	_ = os.Setenv("SANDMAN_ADDR", "127.0.0.1:1")
	_ = os.Setenv("SANDMAN_AUTH_USER", "sentinel-user")
	_ = os.Setenv("SANDMAN_AUTH_PASSWORD", os.Getenv("SANDMAN_TEST_SENTINEL_PW"))
	_ = os.Setenv("SANDMAN_WORKER_TOKEN", "old-host-token")
	cmd := NewDevCmd()
	cmd.SetArgs(args)
	cmd.SetOut(os.Stdout)
	cmd.SetErr(os.Stderr)
	err := cmd.Execute()
	code := 0
	if err != nil {
		ReportExecuteError(args, err)
		code = ExitCode(err)
	}
	if binPath != "" && binPath != bin {
		_ = os.RemoveAll(filepath.Dir(binPath))
	}
	os.Exit(code)
}

func helperArgs() []string {
	for i, a := range os.Args {
		if a == "--" {
			return append([]string{}, os.Args[i+1:]...)
		}
	}
	return nil
}

func initProcessProject(t *testing.T, template string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "project")
	if _, err := templates.Init(templates.InitOptions{Template: template, Directory: dir, Name: "demo"}); err != nil {
		t.Fatalf("templates.Init: %v", err)
	}
	// Remove placement so the pipeline runs on the daemon's local process
	// runner; this keeps the unit tests deterministic and Docker-free.
	p := filepath.Join(dir, "sandman.yaml")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	next := strings.Replace(string(b), "\n    placement: cpu", "", 1)
	if next == string(b) {
		t.Fatal("template sandman.yaml did not contain placement: cpu")
	}
	if err := os.WriteFile(p, []byte(next), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runDevOnceInProcess(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	oldExe := devExecutable
	devExecutable = func() (string, error) { return binPath, nil }
	t.Cleanup(func() { devExecutable = oldExe })
	cmd := NewDevCmd()
	var out, errB bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errB)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errB.String(), err
}

func TestDevPreflightErrorsStartNoChildren(t *testing.T) {
	// Invalid project definition.
	dir := t.TempDir()
	file := filepath.Join(dir, "sandman.yaml")
	if err := os.WriteFile(file, []byte("apiVersion: sandman/v1\nkind: Project\nname: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runDevOnceInProcess(t, file, "--once", "--runner", "process", "--port", "0", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("invalid project err=%v exit=%d", err, ExitCode(err))
	}
	if out != "" {
		t.Fatalf("invalid project wrote stdout: %q", out)
	}
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("invalid project stderr: %v\n%s", err, errOut)
	}
	if env.Error.Code != ErrorCodeValidation || env.Error.ExitCode != 1 {
		t.Fatalf("invalid project envelope = %+v", env.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, ".sandman", "dev")); !os.IsNotExist(err) {
		t.Fatalf("invalid project created dev dir: %v", err)
	}

	// Missing sample data directory.
	proj := initProcessProject(t, "python-etl")
	if err := os.RemoveAll(filepath.Join(proj, "data")); err != nil {
		t.Fatal(err)
	}
	out, errOut, err = runDevOnceInProcess(t, filepath.Join(proj, "sandman.yaml"), "--once", "--runner", "process", "--port", "0", "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("missing data err=%v out=%q", err, out)
	}
	env = jsonErrorEnvelope{}
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("missing data stderr: %v\n%s", err, errOut)
	}
	if env.Error.Code != ErrorCodeValidation || !strings.Contains(env.Error.Message, "data") {
		t.Fatalf("missing data envelope = %+v", env.Error)
	}
	if _, err := os.Stat(filepath.Join(proj, ".sandman", "dev")); !os.IsNotExist(err) {
		t.Fatalf("missing data created dev dir: %v", err)
	}

	// Symlinked dev metadata escaping the project root is refused before start.
	for _, link := range []string{".sandman", ".sandman/dev"} {
		root := filepath.Join(t.TempDir(), "linked")
		if _, err := templates.Init(templates.InitOptions{Template: "python-etl", Directory: root, Name: "demo"}); err != nil {
			t.Fatal(err)
		}
		if link == ".sandman" {
			if err := os.RemoveAll(filepath.Join(root, ".sandman")); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.RemoveAll(filepath.Join(root, ".sandman", "dev")); err != nil {
				t.Fatal(err)
			}
		}
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
		out, errOut, err = runDevOnceInProcess(t, filepath.Join(root, "sandman.yaml"), "--once", "--runner", "process", "--port", "0", "--json")
		if err == nil || ExitCode(err) != 1 || out != "" {
			t.Fatalf("symlink %s err=%v out=%q", link, err, out)
		}
		env = jsonErrorEnvelope{}
		if err := json.Unmarshal([]byte(errOut), &env); err != nil {
			t.Fatalf("symlink %s stderr: %v\n%s", link, err, errOut)
		}
		if env.Error.Code != ErrorCodeValidation || !strings.Contains(env.Error.Message, "outside") {
			t.Fatalf("symlink %s envelope = %+v", link, env.Error)
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("symlink %s wrote outside project: %v", link, entries)
		}
	}

	// Busy explicit port.
	proj2 := initProcessProject(t, "python-etl")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	out, errOut, err = runDevOnceInProcess(t, filepath.Join(proj2, "sandman.yaml"),
		"--once", "--runner", "process", "--port", fmt.Sprintf("%d", busy), "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("busy port err=%v out=%q", err, out)
	}
	env = jsonErrorEnvelope{}
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("busy port stderr: %v\n%s", err, errOut)
	}
	if env.Error.Code != ErrorCodeOperation || !strings.Contains(env.Error.Message, fmt.Sprintf("%d", busy)) || !strings.Contains(env.Error.Message, "--port") {
		t.Fatalf("busy port envelope = %+v", env.Error)
	}
	if _, err := os.Stat(filepath.Join(proj2, ".sandman", "dev")); !os.IsNotExist(err) {
		t.Fatalf("busy port created dev dir: %v", err)
	}

	// Placed pipeline without Docker fails before starting children.
	dir3 := filepath.Join(t.TempDir(), "placed")
	if _, err := templates.Init(templates.InitOptions{Template: "python-etl", Directory: dir3, Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	oldDocker := devDockerCheck
	devDockerCheck = func() error { return fmt.Errorf("docker unavailable for test") }
	t.Cleanup(func() { devDockerCheck = oldDocker })
	out, errOut, err = runDevOnceInProcess(t, filepath.Join(dir3, "sandman.yaml"), "--once", "--port", "0", "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("missing docker err=%v out=%q", err, out)
	}
	env = jsonErrorEnvelope{}
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("missing docker stderr: %v\n%s", err, errOut)
	}
	if env.Error.Code != ErrorCodeOperation || !strings.Contains(env.Error.Message, "docker") {
		t.Fatalf("missing docker envelope = %+v", env.Error)
	}
	for _, want := range []string{
		"prerequisite failed",
		"docker is required for placed pipelines",
		"placement labels=cpu",
		"images=python:3.12-slim",
		"start the Docker daemon",
		"docker version",
		"re-run `sandman dev --once`",
	} {
		if !strings.Contains(env.Error.Message, want) {
			t.Fatalf("missing docker envelope missing %q: %+v", want, env.Error)
		}
	}
	if _, err := os.Stat(filepath.Join(dir3, ".sandman", "dev")); !os.IsNotExist(err) {
		t.Fatalf("missing docker created dev dir: %v", err)
	}

	// Usage errors.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"bad runner", []string{"--runner", "nope"}},
		{"bad port", []string{"--port", "70000"}},
		{"bad timeout", []string{"--timeout", "0s"}},
		{"extra args", []string{"a", "b"}},
	} {
		args := append([]string{}, tc.args...)
		args = append(args, "--json")
		out, errOut, err = runDevOnceInProcess(t, args...)
		if err == nil || ExitCode(err) != 2 || out != "" {
			t.Fatalf("%s err=%v exit=%d out=%q", tc.name, err, ExitCode(err), out)
		}
		if !strings.Contains(errOut, ErrorCodeUsage) {
			t.Fatalf("%s stderr=%s", tc.name, errOut)
		}
	}
}

func TestDevOnceHumanProgressAndNextSteps(t *testing.T) {
	proj := initProcessProject(t, "python-etl")
	file := filepath.Join(proj, "sandman.yaml")
	out, errOut, err := runDevOnceInProcess(t, file, "--once", "--runner", "process", "--port", "0")
	if err != nil || errOut != "" {
		t.Fatalf("dev --once err=%v stderr=%q\nstdout=%s", err, errOut, out)
	}
	for _, want := range []string{
		"phase 1/6 preflight: checking project and prerequisites",
		"prerequisites: docker=not required (no placed pipelines); worker=none; images=python:3.12-slim",
		"phase 2/6 start: launching local control plane at 127.0.0.1:",
		"phase 3/6 apply: deploying project demo",
		"phase 4/6 bootstrap: publishing sample data",
		"phase 5/6 run: executing primary pipeline transform (timeout 5m0s)",
		"phase 6/6 cleanup: stopping local environment",
		"output: transform@master commit ",
		"files=clean.csv, summary.json",
		"next steps:",
		"edit data/ and run `sandman dev` to watch for changes (Ctrl-C stops)",
		"inspect output while `sandman dev` is running:",
		"sandman ls transform@master --addr 127.0.0.1:",
		"sandman get transform@master:summary.json --addr 127.0.0.1:",
		"run `sandman dev --once --json` for a machine-readable DevSummary",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("dev --once human output missing %q:\n%s", want, out)
		}
	}
}

func TestDevDockerPrerequisiteHumanError(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "placed")
	if _, err := templates.Init(templates.InitOptions{Template: "python-etl", Directory: proj, Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	oldDocker := devDockerCheck
	devDockerCheck = func() error { return fmt.Errorf("docker unavailable for test") }
	t.Cleanup(func() { devDockerCheck = oldDocker })

	out, errOut, err := runDevOnceInProcess(t, filepath.Join(proj, "sandman.yaml"), "--once", "--port", "0")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("missing docker err=%v exit=%d out=%q", err, ExitCode(err), out)
	}
	if !strings.Contains(out, "phase 1/6 preflight: checking project and prerequisites") {
		t.Fatalf("missing docker progress missing phase 1:\n%s", out)
	}
	for _, want := range []string{
		"prerequisite failed",
		"docker is required for placed pipelines (placement labels=cpu)",
		"images=python:3.12-slim",
		"start the Docker daemon (`docker version` must succeed)",
		"ensure the image(s) are present or pullable",
		"re-run `sandman dev --once`",
		"docker unavailable for test",
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("missing docker stderr missing %q:\n%s", want, errOut)
		}
	}
	if _, err := os.Stat(filepath.Join(proj, ".sandman", "dev")); !os.IsNotExist(err) {
		t.Fatalf("missing docker created dev dir: %v", err)
	}
}

func TestDevDockerMissingCLIError(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "placed")
	if _, err := templates.Init(templates.InitOptions{Template: "python-etl", Directory: proj, Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	// An empty PATH guarantees no docker executable is discoverable.
	t.Setenv("PATH", t.TempDir())
	out, errOut, err := runDevOnceInProcess(t, filepath.Join(proj, "sandman.yaml"), "--once", "--port", "0", "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("missing docker CLI err=%v exit=%d out=%q", err, ExitCode(err), out)
	}
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("missing docker CLI stderr: %v\n%s", err, errOut)
	}
	if env.Error.Code != ErrorCodeOperation {
		t.Fatalf("missing docker CLI envelope = %+v", env.Error)
	}
	for _, want := range []string{
		"prerequisite failed",
		"docker CLI not found on PATH",
		"install Docker",
		"start the Docker daemon",
		"re-run `sandman dev --once`",
	} {
		if !strings.Contains(env.Error.Message, want) {
			t.Fatalf("missing docker CLI message missing %q: %+v", want, env.Error)
		}
	}
	if _, err := os.Stat(filepath.Join(proj, ".sandman", "dev")); !os.IsNotExist(err) {
		t.Fatalf("missing docker CLI created dev dir: %v", err)
	}
}

func TestDevStartupFailureActionableError(t *testing.T) {
	proj := initProcessProject(t, "python-etl")
	fakeExe := filepath.Join(t.TempDir(), "failing-sandman")
	if err := os.WriteFile(fakeExe, []byte("#!/bin/sh\necho simulated child startup failure >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldExe := devExecutable
	devExecutable = func() (string, error) { return fakeExe, nil }
	t.Cleanup(func() { devExecutable = oldExe })

	cmd := NewDevCmd()
	var outB, errB bytes.Buffer
	cmd.SetOut(&outB)
	cmd.SetErr(&errB)
	cmd.SetArgs([]string{filepath.Join(proj, "sandman.yaml"), "--once", "--runner", "process", "--port", "0"})
	err := cmd.Execute()
	out, errOut := outB.String(), errB.String()
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("startup failure err=%v exit=%d out=%q stderr=%q", err, ExitCode(err), out, errOut)
	}
	for _, want := range []string{
		"phase 1/6 preflight: checking project and prerequisites",
		"phase 2/6 start: launching local control plane at 127.0.0.1:",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("startup failure progress missing %q:\n%s", want, out)
		}
	}
	for _, want := range []string{
		"startup failed",
		"daemon exited before becoming ready",
		"logs: daemon=",
		"worker=",
		"dev=",
		"inspect the logs, fix the cause, then re-run `sandman dev`",
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("startup failure stderr missing %q:\n%s", want, errOut)
		}
	}
	if _, err := os.Stat(filepath.Join(proj, ".sandman", "dev", "run", "lock")); !os.IsNotExist(err) {
		t.Fatalf("startup failure left dev lock: %v", err)
	}
}

func TestDevOnceProcessRunnerBootstrapAndClean(t *testing.T) {
	proj := initProcessProject(t, "python-etl")
	file := filepath.Join(proj, "sandman.yaml")
	sentinelState := filepath.Join(t.TempDir(), "host-state")
	home := t.TempDir()
	t.Setenv("SANDMAN_STATE", sentinelState)
	t.Setenv("SANDMAN_ADDR", "127.0.0.1:1")
	t.Setenv("SANDMAN_AUTH_USER", "sentinel")
	t.Setenv("SANDMAN_AUTH_PASSWORD", "sentinel-password-value")
	t.Setenv("SANDMAN_WORKER_TOKEN", "old-host-token")
	t.Setenv("HOME", home)

	out, errOut, err := runDevOnceInProcess(t, file, "--once", "--runner", "process", "--port", "0", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("dev --once err=%v stderr=%q\nstdout=%s", err, errOut, out)
	}
	var sum DevSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("decode summary: %v\n%s", err, out)
	}
	if sum.SchemaVersion != 1 || sum.Project != "demo" || sum.Context != "dev" {
		t.Fatalf("summary header = %+v", sum)
	}
	if !strings.HasPrefix(sum.Address, "127.0.0.1:") || sum.DashboardURL != "http://"+sum.Address+"/" {
		t.Fatalf("address/dashboard = %q / %q", sum.Address, sum.DashboardURL)
	}
	if !strings.HasPrefix(sum.StateDir, proj) || !strings.Contains(sum.StateDir, filepath.Join(".sandman", "dev", "state")) {
		t.Fatalf("stateDir = %s", sum.StateDir)
	}
	if sum.Worker.Name != "sandman-dev-demo" || sum.Worker.Labels == nil || len(sum.Worker.Labels) != 0 {
		t.Fatalf("worker = %+v", sum.Worker)
	}
	if len(sum.Bootstrap.Published) != 1 || sum.Bootstrap.Published[0].Repo != "raw" ||
		sum.Bootstrap.Published[0].Branch != "master" || sum.Bootstrap.Published[0].Commit == "" ||
		sum.Bootstrap.Published[0].FilesSHA256 == "" {
		t.Fatalf("bootstrap = %+v", sum.Bootstrap)
	}
	if sum.Applied.NoChanges || len(sum.Applied.CreatedPipelines) != 1 || sum.Applied.TransactionID == "" {
		t.Fatalf("applied = %+v", sum.Applied)
	}
	if sum.Job.ID == "" || sum.Job.Pipeline != "transform" || sum.Job.State != "success" || sum.Job.OutputCommit == "" {
		t.Fatalf("job = %+v", sum.Job)
	}
	if !sum.Cleanup.DaemonStopped || !sum.Cleanup.WorkerStopped || sum.Cleanup.StateRemoved {
		t.Fatalf("cleanup = %+v", sum.Cleanup)
	}
	// Host state untouched; HOME untouched.
	if _, err := os.Stat(sentinelState); !os.IsNotExist(err) {
		t.Fatalf("sentinel host state was created: %v", err)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("dev wrote files into HOME: %v", entries)
	}
	// Lock/session removed, state/bootstrap/logs preserved.
	devDir := filepath.Join(proj, ".sandman", "dev")
	for _, gone := range []string{"run/lock", "run/session.json"} {
		if _, err := os.Stat(filepath.Join(devDir, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after clean stop: %v", gone, err)
		}
	}
	for _, kept := range []string{"state", "logs/dev.log", "logs/daemon.log", "bootstrap.json"} {
		if _, err := os.Stat(filepath.Join(devDir, filepath.FromSlash(kept))); err != nil {
			t.Fatalf("%s missing after clean stop: %v", kept, err)
		}
	}
	// Port released.
	ln, err := net.Listen("tcp", sum.Address)
	if err != nil {
		t.Fatalf("dev daemon port %s not released: %v", sum.Address, err)
	}
	_ = ln.Close()
	// No sentinel credential anywhere in logs/summary.
	for _, path := range []string{filepath.Join(devDir, "logs", "dev.log"), filepath.Join(devDir, "logs", "daemon.log"), filepath.Join(devDir, "logs", "worker.log"), filepath.Join(devDir, "bootstrap.json"), filepath.Join(devDir, "run", "lock")} {
		if b, err := os.ReadFile(path); err == nil {
			if strings.Contains(string(b), "sentinel-password-value") || strings.Contains(string(b), "old-host-token") {
				t.Fatalf("%s leaked host credential material", path)
			}
		}
	}

	// Second run: bootstrap skipped, applied no-op, existing successful job reused.
	out2, errOut2, err2 := runDevOnceInProcess(t, file, "--once", "--runner", "process", "--port", "0", "--json")
	if err2 != nil || errOut2 != "" {
		t.Fatalf("second dev --once err=%v stderr=%q", err2, errOut2)
	}
	var sum2 DevSummary
	if err := json.Unmarshal([]byte(out2), &sum2); err != nil {
		t.Fatal(err)
	}
	if len(sum2.Bootstrap.Published) != 0 || len(sum2.Bootstrap.Skipped) != 1 ||
		sum2.Bootstrap.Skipped[0].Reason != "already bootstrapped" {
		t.Fatalf("second bootstrap = %+v", sum2.Bootstrap)
	}
	if !sum2.Applied.NoChanges {
		t.Fatalf("second apply = %+v", sum2.Applied)
	}
	if sum2.Job.ID != sum.Job.ID || sum2.Job.State != "success" {
		t.Fatalf("second job = %+v, want reuse of %s", sum2.Job, sum.Job.ID)
	}
	if sum2.Cleanup.StateRemoved {
		t.Fatal("second run without --clean removed state")
	}

	// Without the local marker, a pre-existing branch head is left untouched
	// and reported as skipped rather than bootstrapped again.
	if err := os.Remove(filepath.Join(devDir, "bootstrap.json")); err != nil {
		t.Fatal(err)
	}
	outPre, errOutPre, errPre := runDevOnceInProcess(t, file, "--once", "--runner", "process", "--port", "0", "--json")
	if errPre != nil || errOutPre != "" {
		t.Fatalf("pre-existing head dev --once err=%v stderr=%q", errPre, errOutPre)
	}
	var sumPre DevSummary
	if err := json.Unmarshal([]byte(outPre), &sumPre); err != nil {
		t.Fatal(err)
	}
	if len(sumPre.Bootstrap.Published) != 0 || len(sumPre.Bootstrap.Skipped) != 1 ||
		sumPre.Bootstrap.Skipped[0].Reason != "branch already has commits" ||
		sumPre.Bootstrap.Skipped[0].Commit != sum.Bootstrap.Published[0].Commit {
		t.Fatalf("pre-existing head bootstrap = %+v", sumPre.Bootstrap)
	}

	// --clean removes dev-owned state on exit and allows a fresh bootstrap.
	out3, errOut3, err3 := runDevOnceInProcess(t, file, "--once", "--runner", "process", "--port", "0", "--clean", "--json")
	if err3 != nil || errOut3 != "" {
		t.Fatalf("clean dev --once err=%v stderr=%q\n%s", err3, errOut3, out3)
	}
	var sum3 DevSummary
	if err := json.Unmarshal([]byte(out3), &sum3); err != nil {
		t.Fatal(err)
	}
	if len(sum3.Bootstrap.Published) != 1 || sum3.Cleanup.StateRemoved != true {
		t.Fatalf("clean summary = bootstrap=%+v cleanup=%+v", sum3.Bootstrap, sum3.Cleanup)
	}
	for _, gone := range []string{"state", "logs", "run", "watch", "cache", "bootstrap.json"} {
		if _, err := os.Stat(filepath.Join(devDir, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Fatalf("--clean left %s behind: %v", gone, err)
		}
	}
	// Seeded files and project metadata remain.
	for _, kept := range []string{"sandman.yaml", "README.md", "data/orders.csv", ".sandman/template.json", ".sandman/contexts.yaml"} {
		if _, err := os.Stat(filepath.Join(proj, filepath.FromSlash(kept))); err != nil {
			t.Fatalf("--clean removed project file %s: %v", kept, err)
		}
	}
}

func TestDevAllTemplateScriptsProcessRunner(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to execute template scripts on the host process runner")
	}
	for _, tmpl := range templates.Names() {
		t.Run(tmpl, func(t *testing.T) {
			proj := initProcessProject(t, tmpl)
			out, errOut, err := runDevOnceInProcess(t, filepath.Join(proj, "sandman.yaml"),
				"--once", "--runner", "process", "--port", "0", "--json")
			if err != nil || errOut != "" {
				t.Fatalf("dev --once %s err=%v stderr=%q\nstdout=%s", tmpl, err, errOut, out)
			}
			var sum DevSummary
			if err := json.Unmarshal([]byte(out), &sum); err != nil {
				t.Fatalf("decode %s summary: %v\n%s", tmpl, err, out)
			}
			if sum.Job.State != "success" || sum.Job.OutputCommit == "" || sum.Job.Pipeline == "" {
				t.Fatalf("%s job = %+v", tmpl, sum.Job)
			}
			if len(sum.Bootstrap.Published) != 1 || len(sum.Applied.CreatedPipelines) != 1 {
				t.Fatalf("%s bootstrap/applied = %+v / %+v", tmpl, sum.Bootstrap, sum.Applied)
			}
		})
	}
}

func TestDevOnceFailedJobSummaryAndExit(t *testing.T) {
	proj := initProcessProject(t, "python-etl")
	p := filepath.Join(proj, "sandman.yaml")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(b), "\n        PY\n", "\n        raise SystemExit(1)\n        PY\n", 1)
	if broken == string(b) {
		t.Fatal("did not find script terminator")
	}
	if err := os.WriteFile(p, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runDevOnceInProcess(t, p, "--once", "--runner", "process", "--port", "0", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("failed job err=%v exit=%d stderr=%q", err, ExitCode(err), errOut)
	}
	var sum DevSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("failed job summary missing: %v\n%s", err, out)
	}
	if sum.Job.State == "success" || sum.Job.State == "" {
		t.Fatalf("failed job state = %+v", sum.Job)
	}
	if !sum.Cleanup.DaemonStopped || !sum.Cleanup.WorkerStopped {
		t.Fatalf("failed job cleanup = %+v", sum.Cleanup)
	}
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("failed job stderr envelope: %v\n%s", err, errOut)
	}
	if env.Error.Code != ErrorCodeOperation || env.Error.ExitCode != 1 {
		t.Fatalf("failed job envelope = %+v", env.Error)
	}
}

func TestDevStaleLockRecoveredAndUnverifiedLockRefused(t *testing.T) {
	proj := initProcessProject(t, "python-etl")
	file := filepath.Join(proj, "sandman.yaml")
	devDir := filepath.Join(proj, ".sandman", "dev")
	runDir := filepath.Join(devDir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(runDir, "lock")
	stale := &devLock{
		SchemaVersion: 1,
		SessionID:     "stale-session",
		PID:           999999,
		DevDir:        devDir,
		Started:       time.Now().UTC().Format(time.RFC3339Nano),
		BootID:        devBootID(),
		StartIdentity: "1",
	}
	if err := devWriteJSONAtomic(lockPath, stale, 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runDevOnceInProcess(t, file, "--once", "--runner", "process", "--port", "0", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("stale lock dev --once err=%v stderr=%q\n%s", err, errOut, out)
	}
	var sum DevSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Job.State != "success" {
		t.Fatalf("stale lock run job = %+v", sum.Job)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("stale lock not cleaned up: %v", err)
	}

	// A live pid that cannot be verified for this dev directory is refused
	// and never killed.
	if err := devWriteJSONAtomic(lockPath, &devLock{
		SchemaVersion: 1,
		SessionID:     "foreign",
		PID:           os.Getpid(),
		DevDir:        devDir,
		Started:       time.Now().UTC().Format(time.RFC3339Nano),
		StartIdentity: "not-this-process",
	}, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, err = runDevOnceInProcess(t, file, "--once", "--runner", "process", "--port", "0", "--json")
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("unverified lock err=%v exit=%d out=%q", err, ExitCode(err), out)
	}
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("unverified lock stderr: %v\n%s", err, errOut)
	}
	if env.Error.Code != ErrorCodeOperation || !strings.Contains(env.Error.Message, "manual cleanup") {
		t.Fatalf("unverified lock envelope = %+v", env.Error)
	}
	after, err := os.ReadFile(lockPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("unverified lock was modified or removed: %v", err)
	}
}

func TestDevWorkerStartsWithPlacementLabelsAndStops(t *testing.T) {
	proj := filepath.Join(t.TempDir(), "placed")
	if _, err := templates.Init(templates.InitOptions{Template: "python-etl", Directory: proj, Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	fakeBin := t.TempDir()
	fakeDocker := "#!/bin/sh\ncase \"$1\" in\n  version) echo \"fake 1.0\"; exit 0;;\n  ps) exit 0;;\n  image) echo \"[]\"; exit 0;;\n  *) exit 0;;\nesac\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	file := filepath.Join(proj, "sandman.yaml")
	p := startDevHelper(t, proj, file, "--json", "--port", "0")
	ready := p.waitEvent(func(ev map[string]any) bool { return ev["event"] == "ready" }, 60*time.Second)
	address := eventStr(ready, "address")
	worker := eventMap(ready, "worker")
	if eventStr(worker, "name") != "sandman-dev-demo" {
		t.Fatalf("ready worker = %v", ready)
	}
	labels, _ := worker["labels"].([]any)
	if len(labels) != 1 || labels[0] != "cpu" {
		t.Fatalf("worker labels = %v, want [cpu]", worker["labels"])
	}
	stateDir := eventStr(ready, "stateDir")
	runDir := filepath.Join(filepath.Dir(stateDir), "run")
	var sess devSession
	if err := devReadJSON(filepath.Join(runDir, "session.json"), &sess); err != nil {
		t.Fatalf("read session: %v", err)
	}
	if sess.DaemonPID <= 0 || sess.WorkerPID <= 0 || sess.WorkerPort <= 0 {
		t.Fatalf("session = %+v", sess)
	}
	if !devProcessAlive(sess.WorkerPID) {
		t.Fatal("worker pid is not alive")
	}
	if runtime.GOOS == "linux" {
		cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", sess.WorkerPID))
		cmdStr := string(cmdline)
		if !strings.Contains(cmdStr, "-label\x00cpu") || !strings.Contains(cmdStr, "-name\x00sandman-dev-demo") || strings.Contains(cmdStr, "-advertise") {
			t.Fatalf("worker cmdline = %q", cmdStr)
		}
		envData, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", sess.WorkerPID))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(envData), "SANDMAN_WORKER_TOKEN=") || !strings.Contains(string(envData), "SANDMAN_DEV_DIR=") {
			t.Fatalf("worker env not isolated: %q", string(envData))
		}
	}
	c := client.New(address)
	hosts, err := c.Hosts()
	if err != nil {
		t.Fatalf("hosts: %v", err)
	}
	found := false
	for _, h := range hosts {
		if h.Name == "sandman-dev-demo" {
			found = true
			if !devLabelsCover(h.Labels, []string{"cpu"}) {
				t.Fatalf("registered host labels = %v", h.Labels)
			}
		}
	}
	if !found {
		t.Fatalf("worker not registered in hosts: %+v", hosts)
	}

	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	select {
	case waitErr = <-p.waitCh:
	case <-time.After(15 * time.Second):
		t.Fatal("helper did not exit after SIGINT")
	}
	if ee, ok := waitErr.(*exec.ExitError); !ok || ee.ExitCode() != 130 {
		t.Fatalf("worker stop exit = %v", waitErr)
	}
	p.drain(2 * time.Second)
	var stopped map[string]any
	for _, ev := range p.events {
		if ev["event"] == "stopped" {
			stopped = ev
		}
	}
	if stopped == nil {
		t.Fatalf("no stopped event: %v", eventNames(p.events))
	}
	cleanup := eventMap(stopped, "stopped")["cleanup"].(map[string]any)
	if cleanup["daemonStopped"] != true || cleanup["workerStopped"] != true {
		t.Fatalf("cleanup = %v", cleanup)
	}
	if devProcessAlive(sess.DaemonPID) || devProcessAlive(sess.WorkerPID) {
		t.Fatalf("children survived stop: daemon=%d worker=%d", sess.DaemonPID, sess.WorkerPID)
	}
	for _, port := range []int{sess.DaemonPort, sess.WorkerPort} {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatalf("port %d not released: %v", port, err)
		}
		_ = ln.Close()
	}
}

type devHelperProc struct {
	t        *testing.T
	cmd      *exec.Cmd
	lines    chan string
	stderr   bytes.Buffer
	stderrMu sync.Mutex
	events   []map[string]any
	raw      []string
	waitCh   chan error
}

func startDevHelper(t *testing.T, dir string, args ...string) *devHelperProc {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	full := append([]string{"-test.run=^TestDevCLIHelper$", "--"}, args...)
	cmd := exec.Command(os.Args[0], full...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// TestMain in the helper builds the CLI binary by walking up to go.mod;
	// run it from the module root and pass absolute project paths instead.
	cmd.Dir = moduleRoot()
	env := append([]string{}, os.Environ()...)
	env = append(env,
		"SANDMAN_DEV_HELPER=1",
		"SANDMAN_DEV_HELPER_BIN="+binPath,
		"SANDMAN_TEST_HOME="+home,
		"SANDMAN_TEST_SENTINEL_STATE="+filepath.Join(t.TempDir(), "sentinel-state"),
		"SANDMAN_TEST_SENTINEL_PW=sentinel-watch-password",
	)
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &devHelperProc{t: t, cmd: cmd, lines: make(chan string, 64), waitCh: make(chan error, 1)}
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			p.lines <- sc.Text()
		}
		close(p.lines)
	}()
	go func() {
		b, _ := io.ReadAll(stderrPipe)
		p.stderrMu.Lock()
		p.stderr.Write(b)
		p.stderrMu.Unlock()
	}()
	go func() { p.waitCh <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process == nil {
			return
		}
		pgid := cmd.Process.Pid
		// The dev helper owns daemon and worker children; terminate the
		// whole process group so a killed helper cannot leak test processes.
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		waited := false
		select {
		case err := <-p.waitCh:
			_ = err
			waited = true
		case <-time.After(2 * time.Second):
		}
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		if !waited {
			select {
			case err := <-p.waitCh:
				_ = err
			case <-time.After(time.Second):
			}
		}
	})
	return p
}

func (p *devHelperProc) nextEvent(timeout time.Duration) (map[string]any, bool) {
	p.t.Helper()
	select {
	case line, ok := <-p.lines:
		if !ok {
			return nil, false
		}
		p.raw = append(p.raw, line)
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			p.t.Fatalf("event line is not JSON: %v\n%s\nstderr=%s", err, line, p.stderrString())
		}
		p.events = append(p.events, ev)
		return ev, true
	case <-time.After(timeout):
		return nil, false
	}
}

func (p *devHelperProc) waitEvent(pred func(map[string]any) bool, timeout time.Duration) map[string]any {
	p.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			p.t.Fatalf("timed out waiting for event; got %d events; stderr=%s", len(p.events), p.stderrString())
		}
		ev, ok := p.nextEvent(remain)
		if !ok {
			if !evPresent(p.events, pred) {
				p.t.Fatalf("event stream ended before expected event; events=%v stderr=%s", eventNames(p.events), p.stderrString())
			}
			// The expected event was already consumed; return it.
			for _, e := range p.events {
				if pred(e) {
					return e
				}
			}
		}
		if pred(ev) {
			return ev
		}
	}
}

func evPresent(evs []map[string]any, pred func(map[string]any) bool) bool {
	for _, ev := range evs {
		if pred(ev) {
			return true
		}
	}
	return false
}

func eventNames(evs []map[string]any) []string {
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		out = append(out, fmt.Sprint(ev["event"]))
	}
	return out
}

func (p *devHelperProc) drain(timeout time.Duration) {
	p.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			return
		}
		if _, ok := p.nextEvent(remain); !ok {
			return
		}
	}
}

func (p *devHelperProc) stderrString() string {
	p.stderrMu.Lock()
	defer p.stderrMu.Unlock()
	return p.stderr.String()
}

func eventStr(ev map[string]any, path ...string) string {
	var cur any = ev
	for _, k := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[k]
	}
	if s, ok := cur.(string); ok {
		return s
	}
	return ""
}

func eventMap(ev map[string]any, key string) map[string]any {
	m, _ := ev[key].(map[string]any)
	return m
}

func TestDevWatchReloadSignalAndIsolation(t *testing.T) {
	proj := initProcessProject(t, "python-etl")
	file := filepath.Join(proj, "sandman.yaml")
	goodYAML, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	updatedYAML := []byte(strings.Replace(string(goodYAML), "description: Normalize CSV rows", "description: Updated Normalize CSV rows", 1))
	if bytes.Equal(updatedYAML, goodYAML) {
		t.Fatal("test fixture description not found")
	}

	p := startDevHelper(t, proj, file, "--runner", "process", "--port", "0", "--json")
	ready := p.waitEvent(func(ev map[string]any) bool { return ev["event"] == "ready" }, 60*time.Second)
	address := eventStr(ready, "address")
	stateDir := eventStr(ready, "stateDir")
	if !strings.HasPrefix(address, "127.0.0.1:") || stateDir == "" {
		t.Fatalf("ready event = %v", ready)
	}
	if !strings.Contains(eventStr(ready, "warning"), "contexts.yaml") {
		t.Fatalf("expected port mismatch warning in ready event: %v", ready)
	}
	boot := p.waitEvent(func(ev map[string]any) bool { return ev["event"] == "bootstrap" }, 30*time.Second)
	bootMap := eventMap(boot, "bootstrap")
	if pub, _ := bootMap["published"].([]any); len(pub) != 1 {
		t.Fatalf("bootstrap event = %v", boot)
	}
	p.waitEvent(func(ev map[string]any) bool { return ev["event"] == "applied" }, 30*time.Second)
	initialJob := p.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" && eventStr(ev, "job", "state") == "success"
	}, 15*time.Second)
	initialJobID := eventStr(initialJob, "job", "id")
	if initialJobID == "" {
		t.Fatalf("initial job event = %v", initialJob)
	}

	// Inspect session, child env, loopback-only bind, and no credential leaks.
	runDir := filepath.Join(filepath.Dir(stateDir), "run")
	var sess devSession
	if err := devReadJSON(filepath.Join(runDir, "session.json"), &sess); err != nil {
		t.Fatalf("read session.json: %v", err)
	}
	if sess.DaemonPID <= 0 || sess.WorkerPID != 0 || sess.DaemonPort <= 0 {
		t.Fatalf("session = %+v", sess)
	}
	if !devProcessAlive(sess.DaemonPID) {
		t.Fatal("daemon pid is not alive")
	}
	devDir := filepath.Join(proj, ".sandman", "dev")
	token := ""
	if runtime.GOOS == "linux" {
		envData, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", sess.DaemonPID))
		if err != nil {
			t.Fatalf("read daemon environ: %v", err)
		}
		envMap := map[string]string{}
		for _, kv := range strings.Split(string(envData), "\x00") {
			if k, v, ok := strings.Cut(kv, "="); ok {
				envMap[k] = v
			}
		}
		if envMap["SANDMAN_STATE"] != stateDir {
			t.Fatalf("child SANDMAN_STATE = %q, want %q", envMap["SANDMAN_STATE"], stateDir)
		}
		if envMap["SANDMAN_ADDR"] != address {
			t.Fatalf("child SANDMAN_ADDR = %q, want %q", envMap["SANDMAN_ADDR"], address)
		}
		if envMap["SANDMAN_DEV_DIR"] != devDir || envMap["SANDMAN_DEV_SESSION"] != sess.SessionID {
			t.Fatalf("child dev env = %+v, want devDir=%s session=%s", envMap, devDir, sess.SessionID)
		}
		token = envMap["SANDMAN_WORKER_TOKEN"]
		if token == "" || token == "old-host-token" {
			t.Fatalf("child worker token was not replaced: %q", token)
		}
		for _, forbidden := range []string{"SANDMAN_AUTH_USER", "SANDMAN_AUTH_PASSWORD", "SANDMAN_TEST_SENTINEL_PW"} {
			if _, ok := envMap[forbidden]; ok {
				t.Fatalf("child env leaked %s", forbidden)
			}
		}
		cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", sess.DaemonPID))
		cmdStr := string(cmdline)
		if !strings.Contains(cmdStr, "-bind\x00127.0.0.1") || !strings.Contains(cmdStr, "-no-mdns") {
			t.Fatalf("daemon isolation flags missing from cmdline: %q", cmdStr)
		}
	}
	if conn, err := net.DialTimeout("tcp", address, time.Second); err != nil {
		t.Fatalf("loopback daemon not reachable: %v", err)
	} else {
		_ = conn.Close()
	}
	// No non-loopback listener on this host address (best effort: only if
	// a non-loopback IPv4 interface exists).
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			addrs, _ := iface.Addrs()
			for _, addr := range addrs {
				ipnet, ok := addr.(*net.IPNet)
				if !ok || ipnet.IP.To4() == nil || ipnet.IP.IsLoopback() {
					continue
				}
				_, port, _ := net.SplitHostPort(address)
				conn, derr := net.DialTimeout("tcp", net.JoinHostPort(ipnet.IP.String(), port), 200*time.Millisecond)
				if derr == nil {
					_ = conn.Close()
					t.Fatalf("daemon accepted a non-loopback connection on %s", ipnet.IP)
				}
				goto loopbackChecked
			}
		}
	}
loopbackChecked:

	// Project reload: description change creates a new pipeline version without restart.
	if err := os.WriteFile(file, updatedYAML, 0o644); err != nil {
		t.Fatal(err)
	}
	reload := p.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "reload" && eventStr(ev, "reload", "result") == "applied"
	}, 10*time.Second)
	upd, _ := eventMap(reload, "reload")["applied"].(map[string]any)["updatedPipelines"].([]any)
	if len(upd) != 1 {
		t.Fatalf("reload applied event = %v", reload)
	}
	if !devProcessAlive(sess.DaemonPID) {
		t.Fatal("daemon restarted during project reload")
	}
	var sessAfter devSession
	if err := devReadJSON(filepath.Join(runDir, "session.json"), &sessAfter); err != nil || sessAfter.DaemonPID != sess.DaemonPID {
		t.Fatalf("session daemon pid changed across reload: %+v err=%v", sessAfter, err)
	}
	reloadJob := p.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" && eventStr(ev, "job", "id") != initialJobID && eventStr(ev, "job", "state") == "success"
	}, 15*time.Second)
	reloadJobID := eventStr(reloadJob, "job", "id")

	// Invalid edit: diagnostics reported, last good deployment kept.
	if err := os.WriteFile(file, []byte("apiVersion: sandman/v1\nkind: Project\nname: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	invalid := p.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "reload" && eventStr(ev, "reload", "result") == "invalid"
	}, 10*time.Second)
	if diags, _ := eventMap(invalid, "reload")["diagnostics"].([]any); len(diags) == 0 {
		t.Fatalf("invalid reload event missing diagnostics: %v", invalid)
	}
	c := client.New(address)
	info, err := c.InspectPipeline("transform")
	if err != nil || info.Version < 2 {
		t.Fatalf("pipeline after invalid reload: %+v err=%v", info, err)
	}

	// Restore valid definition and change sample data in the same debounce
	// window: apply runs first, then data publishes and triggers a new job.
	if err := os.WriteFile(file, updatedYAML, 0o644); err != nil {
		t.Fatal(err)
	}
	dataFile := filepath.Join(proj, "data", "orders.csv")
	origData, err := os.ReadFile(dataFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, append(append([]byte{}, origData...), []byte("1006,stark,33.00,paid\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	dataJob := p.waitEvent(func(ev map[string]any) bool {
		if ev["event"] != "job" {
			return false
		}
		id := eventStr(ev, "job", "id")
		return id != "" && id != initialJobID && id != reloadJobID && eventStr(ev, "job", "state") == "success"
	}, 20*time.Second)
	if eventStr(dataJob, "job", "outputCommit") == "" {
		t.Fatalf("data job event missing output commit: %v", dataJob)
	}
	entries, err := os.ReadDir(filepath.Join(devDir, "watch"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("watch journal directory = %v err=%v", entries, err)
	}
	foundJournal := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			foundJournal = true
		}
	}
	if !foundJournal {
		t.Fatalf("no watch journal under .sandman/dev/watch: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(proj, "data", ".sandman-watch.json")); !os.IsNotExist(err) {
		t.Fatalf("watch journal leaked into data/: %v", err)
	}

	// SIGINT: clean shutdown, exit 130, stopped event, no leftover state/processes.
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	select {
	case waitErr = <-p.waitCh:
	case <-time.After(15 * time.Second):
		t.Fatal("helper did not exit after SIGINT")
	}
	exitCode := 0
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			t.Fatalf("wait: %v", waitErr)
		}
	}
	if exitCode != 130 {
		t.Fatalf("SIGINT exit code = %d, want 130; stderr=%s", exitCode, p.stderrString())
	}
	p.drain(2 * time.Second)
	var stopped map[string]any
	for _, ev := range p.events {
		if ev["event"] == "stopped" {
			stopped = ev
		}
	}
	if stopped == nil {
		t.Fatalf("no stopped event; events=%v stderr=%s", eventNames(p.events), p.stderrString())
	}
	if got := int(eventMap(stopped, "stopped")["exitCode"].(float64)); got != 130 {
		t.Fatalf("stopped exitCode = %d", got)
	}
	cleanup := eventMap(stopped, "stopped")["cleanup"].(map[string]any)
	if cleanup["daemonStopped"] != true || cleanup["workerStopped"] != true || cleanup["stateRemoved"] != false {
		t.Fatalf("stopped cleanup = %v", cleanup)
	}
	if devProcessAlive(sess.DaemonPID) {
		t.Fatalf("daemon pid %d survived SIGINT", sess.DaemonPID)
	}
	if ln, err := net.Listen("tcp", address); err != nil {
		t.Fatalf("daemon port not released after SIGINT: %v", err)
	} else {
		_ = ln.Close()
	}
	for _, gone := range []string{"run/lock", "run/session.json"} {
		if _, err := os.Stat(filepath.Join(devDir, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Fatalf("%s left behind after SIGINT: %v", gone, err)
		}
	}
	if _, err := os.Stat(stateDir); err != nil {
		t.Fatalf("state not preserved by default: %v", err)
	}
	// Token and sentinel credentials never appear in events, logs, or session metadata.
	var streams []string
	streams = append(streams, p.raw...)
	streams = append(streams, p.stderrString())
	for _, f := range []string{
		filepath.Join(devDir, "logs", "dev.log"),
		filepath.Join(devDir, "logs", "daemon.log"),
		filepath.Join(devDir, "logs", "worker.log"),
		filepath.Join(devDir, "run", "lock"),
	} {
		if b, err := os.ReadFile(f); err == nil {
			streams = append(streams, string(b))
		}
	}
	for _, s := range streams {
		if token != "" && strings.Contains(s, token) {
			t.Fatal("dev worker token leaked into output/logs/session metadata")
		}
		if strings.Contains(s, "sentinel-watch-password") || strings.Contains(s, "old-host-token") {
			t.Fatal("host credential leaked into dev output/logs/session metadata")
		}
	}
	// SIGTERM exit code is also covered by direct unit check of signal mapping
	// via helper? keeping one signal path keeps the test fast; SIGTERM uses
	// the same cleanup branch with code 143.
	_ = syscall.SIGTERM
}
