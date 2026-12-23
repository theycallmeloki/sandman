package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"sandman/internal/project"
	"sandman/internal/templates"
)

func saveDevPreflightSeams(t *testing.T) {
	t.Helper()
	oldLook := devDockerLookPath
	oldCmd := devDockerCommand
	oldCheck := devDockerCheck
	oldImage := devDockerImageCheck
	oldPlacement := devPlacementCheck
	oldGPU := devAvailableGPUCount
	t.Cleanup(func() {
		devDockerLookPath = oldLook
		devDockerCommand = oldCmd
		devDockerCheck = oldCheck
		devDockerImageCheck = oldImage
		devPlacementCheck = oldPlacement
		devAvailableGPUCount = oldGPU
	})
}

func placedTestProject(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "placed")
	if _, err := templates.Init(templates.InitOptions{Template: "python-etl", Directory: dir, Name: "demo"}); err != nil {
		t.Fatalf("templates.Init: %v", err)
	}
	return filepath.Join(dir, "sandman.yaml")
}

func writeGPUPlacementProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	doc := `apiVersion: sandman/v1
kind: Project
name: gpu-demo
repos:
  - name: raw
images:
  - name: runtime
    image: python:3.12-slim
inputs:
  - name: raw_files
    repo: raw
    branch: master
    glob: "/*.csv"
resources:
  - name: gpu
    requests:
      gpu: 1
pipelines:
  - name: transform
    image: runtime
    placement: gpu
    resources: gpu
    input: raw_files
    cmd:
      - sh
      - -c
      - echo ok
`
	path := filepath.Join(dir, "sandman.yaml")
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func devPreflightDiagnostic(t *testing.T, err error) *devPrerequisiteDiagnostic {
	t.Helper()
	var diag *devPrerequisiteDiagnostic
	if !errors.As(err, &diag) || diag == nil {
		t.Fatalf("err = %v (%T), want *devPrerequisiteDiagnostic", err, err)
	}
	return diag
}

func TestDevDockerRuntimeDiagnosticClassification(t *testing.T) {
	const (
		urlPassFixture  = "urlpass123"
		bearerFixture   = "bearervalue123"
		flagFixture     = "flagvalue123"
		assignFixture   = "assignvalue123"
		jsonAuthFixture = "jsonauthvalue123"
		envPassFixture  = "envpassvalue123"
	)
	cases := []struct {
		name               string
		lookPathErr        error
		output             string
		runErr             error
		wantClass          string
		wantRootContains   []string
		wantRootAbsent     []string
		wantRemediation    []string
		checkDeterministic bool
	}{
		{
			name:             "cli missing",
			lookPathErr:      &exec.Error{Name: "docker", Err: exec.ErrNotFound},
			wantClass:        devDiagDockerCLIMissing,
			wantRootContains: []string{"docker", "executable file not found"},
			wantRemediation:  []string{"install Docker", "PATH"},
		},
		{
			name:      "daemon stopped multi-line output",
			output:    "Client:\n Version: 24.0.7\n API version: 1.43\nCannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?\n",
			runErr:    errors.New("exit status 1"),
			wantClass: devDiagDockerDaemonUnreachable,
			wantRootContains: []string{
				"Cannot connect to the Docker daemon",
				"Is the docker daemon running?",
			},
			wantRootAbsent:  []string{"Version: 24.0.7", "API version: 1.43"},
			wantRemediation: []string{"start the Docker daemon", "docker version"},
		},
		{
			name:             "daemon unreachable",
			output:           "Cannot connect to the Docker daemon at tcp://127.0.0.1:2375. Is the docker daemon running?\n",
			runErr:           errors.New("exit status 1"),
			wantClass:        devDiagDockerDaemonUnreachable,
			wantRootContains: []string{"Cannot connect to the Docker daemon"},
			wantRemediation:  []string{"start the Docker daemon"},
		},
		{
			name:             "socket permission denied",
			output:           "Got permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock: Get \"http://%2Fvar%2Frun%2Fdocker.sock/v1.43/_ping\": dial unix /var/run/docker.sock: connect: permission denied\n",
			runErr:           errors.New("exit status 1"),
			wantClass:        devDiagDockerSocketPermission,
			wantRootContains: []string{"permission denied"},
			wantRemediation:  []string{"Docker socket", "docker"},
		},
		{
			name:             "generic runtime failure",
			output:           "unexpected runtime error\n",
			runErr:           errors.New("exit status 1"),
			wantClass:        devDiagDockerDaemonUnreachable,
			wantRootContains: []string{"unexpected runtime error"},
			wantRemediation:  []string{"start the Docker daemon"},
		},
		{
			name: "secrets removed and deterministic",
			output: "Client:\n Version: 24.0.7\n" +
				"Cannot connect to the Docker daemon at unix:///var/run/docker.sock: GET https://alice:" + urlPassFixture + "@registry.example/v2/ " +
				"Authorization: Bearer " + bearerFixture + " --password " + flagFixture + " password=" + assignFixture + ` {"auth":"` + jsonAuthFixture + `"} SANDMAN_AUTH_PASSWORD=` + envPassFixture + "\n",
			runErr:             errors.New("exit status 1"),
			wantClass:          devDiagDockerDaemonUnreachable,
			wantRootContains:   []string{"Cannot connect to the Docker daemon", "[REDACTED]"},
			wantRootAbsent:     []string{urlPassFixture, bearerFixture, flagFixture, assignFixture, jsonAuthFixture, envPassFixture},
			wantRemediation:    []string{"start the Docker daemon"},
			checkDeterministic: true,
		},
		{
			name: "keeps error line after long noise and bounds size",
			output: "Client:\n Version: 24.0.7\n" +
				strings.Repeat("noise-detail-", 80) + "\n" +
				"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?\n",
			runErr:           errors.New("exit status 1"),
			wantClass:        devDiagDockerDaemonUnreachable,
			wantRootContains: []string{"Cannot connect to the Docker daemon"},
			wantRemediation:  []string{"start the Docker daemon"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saveDevPreflightSeams(t)
			if strings.Contains(tc.name, "secrets") {
				t.Setenv("SANDMAN_AUTH_PASSWORD", envPassFixture)
			}
			devDockerLookPath = func(string) (string, error) {
				if tc.lookPathErr != nil {
					return "", tc.lookPathErr
				}
				return "/usr/bin/docker", nil
			}
			devDockerCommand = func(_ time.Duration, args ...string) (string, error) {
				if len(args) == 0 || args[0] != "version" {
					t.Fatalf("unexpected docker args: %v", args)
				}
				return tc.output, tc.runErr
			}
			err := devCheckDockerRuntime()
			if err == nil {
				t.Fatal("devCheckDockerRuntime succeeded, want classified diagnostic")
			}
			diag := devPreflightDiagnostic(t, err)
			if diag.Class != tc.wantClass {
				t.Fatalf("class = %q, want %q (diag=%+v)", diag.Class, tc.wantClass, diag)
			}
			for _, want := range tc.wantRootContains {
				if !strings.Contains(diag.RootCause, want) {
					t.Fatalf("root cause %q missing %q", diag.RootCause, want)
				}
			}
			for _, absent := range tc.wantRootAbsent {
				if strings.Contains(diag.RootCause, absent) || strings.Contains(diag.String(), absent) {
					t.Fatalf("diagnostic leaked %q: %q", absent, diag.String())
				}
			}
			for _, want := range tc.wantRemediation {
				if !strings.Contains(diag.Remediation, want) {
					t.Fatalf("remediation %q missing %q", diag.Remediation, want)
				}
			}
			if len([]rune(diag.RootCause)) > devRootCauseMaxRunes {
				t.Fatalf("root cause length = %d, want <= %d", len([]rune(diag.RootCause)), devRootCauseMaxRunes)
			}
			if tc.checkDeterministic {
				again := devPreflightDiagnostic(t, devCheckDockerRuntime())
				if again.RootCause != diag.RootCause || again.String() != diag.String() {
					t.Fatalf("diagnostic not deterministic:\nfirst:  %q\nsecond: %q", diag.String(), again.String())
				}
			}
		})
	}
}

func TestDevDockerImageDiagnosticClassification(t *testing.T) {
	const (
		proxySecret = "proxy_secret_123"
		probeSecret = "probe_secret_token"
	)
	cases := []struct {
		name               string
		inspectOut         string
		inspectErr         error
		manifestOut        string
		manifestErr        error
		wantNil            bool
		wantClass          string
		wantRootContains   []string
		wantRootAbsent     []string
		wantRemediation    []string
		wantManifestCalled bool
	}{
		{
			name:       "image present locally",
			inspectOut: "sha256:abc\n",
			wantNil:    true,
		},
		{
			name:               "image missing locally but pullable",
			inspectOut:         "Error response from daemon: No such image: python:3.12-slim\n",
			inspectErr:         errors.New("exit status 1"),
			manifestOut:        `{"schemaVersion":2}`,
			wantNil:            true,
			wantManifestCalled: true,
		},
		{
			name:               "image missing offline",
			inspectOut:         "Error response from daemon: No such image: python:3.12-slim\n",
			inspectErr:         errors.New("exit status 1"),
			manifestOut:        "dial tcp: lookup registry-1.docker.io: no such host (https://bob:" + proxySecret + "@proxy.example Authorization: Bearer " + probeSecret + ")\n",
			manifestErr:        errors.New("exit status 1"),
			wantClass:          devDiagDockerImageMissing,
			wantRootContains:   []string{"registry-1.docker.io", "no such host", "[REDACTED]"},
			wantRootAbsent:     []string{proxySecret, probeSecret},
			wantRemediation:    []string{"docker pull python:3.12-slim", "online"},
			wantManifestCalled: true,
		},
		{
			name:               "registry unavailable",
			inspectOut:         "Error response from daemon: No such image: python:3.12-slim\n",
			inspectErr:         errors.New("exit status 1"),
			manifestOut:        "Error response from daemon: Get \"https://registry-1.docker.io/v2/\": unauthorized: authentication required\n",
			manifestErr:        errors.New("exit status 1"),
			wantClass:          devDiagDockerRegistryUnavailable,
			wantRootContains:   []string{"unauthorized"},
			wantRemediation:    []string{"credentials", "pre-pull python:3.12-slim"},
			wantManifestCalled: true,
		},
		{
			name:               "image inspect socket permission denied",
			inspectOut:         "Got permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock: connect: permission denied\n",
			inspectErr:         errors.New("exit status 1"),
			wantClass:          devDiagDockerSocketPermission,
			wantRootContains:   []string{"permission denied"},
			wantRemediation:    []string{"Docker socket"},
			wantManifestCalled: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saveDevPreflightSeams(t)
			manifestCalled := false
			devDockerCommand = func(_ time.Duration, args ...string) (string, error) {
				if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
					return tc.inspectOut, tc.inspectErr
				}
				if len(args) >= 2 && args[0] == "manifest" && args[1] == "inspect" {
					manifestCalled = true
					return tc.manifestOut, tc.manifestErr
				}
				t.Fatalf("unexpected docker args: %v", args)
				return "", nil
			}
			err := devCheckDockerImage("python:3.12-slim")
			if manifestCalled != tc.wantManifestCalled {
				t.Fatalf("manifest inspect called = %t, want %t", manifestCalled, tc.wantManifestCalled)
			}
			if tc.wantNil {
				if err != nil {
					t.Fatalf("devCheckDockerImage = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("devCheckDockerImage succeeded, want classified diagnostic")
			}
			diag := devPreflightDiagnostic(t, err)
			if diag.Class != tc.wantClass {
				t.Fatalf("class = %q, want %q (diag=%+v)", diag.Class, tc.wantClass, diag)
			}
			for _, want := range tc.wantRootContains {
				if !strings.Contains(diag.RootCause, want) {
					t.Fatalf("root cause %q missing %q", diag.RootCause, want)
				}
			}
			for _, absent := range tc.wantRootAbsent {
				if strings.Contains(diag.RootCause, absent) || strings.Contains(diag.String(), absent) {
					t.Fatalf("diagnostic leaked %q: %q", absent, diag.String())
				}
			}
			for _, want := range tc.wantRemediation {
				if !strings.Contains(diag.Remediation, want) {
					t.Fatalf("remediation %q missing %q", diag.Remediation, want)
				}
			}
		})
	}
}

func TestDevPlacementDiagnosticAvailability(t *testing.T) {
	file := writeGPUPlacementProject(t)
	p, rep := project.ParseFile(file)
	if !rep.Valid {
		t.Fatalf("GPU project invalid: %+v", rep.Diagnostics)
	}
	if gpu := devPlacementGPURequirement(p); gpu != 1 {
		t.Fatalf("devPlacementGPURequirement = %d, want 1", gpu)
	}
	saveDevPreflightSeams(t)
	devAvailableGPUCount = func() int { return 1 }
	if err := devCheckDevPlacement(p); err != nil {
		t.Fatalf("placement with GPU available = %v, want nil", err)
	}
	devAvailableGPUCount = func() int { return 0 }
	err := devCheckDevPlacement(p)
	if err == nil {
		t.Fatal("placement with no GPU succeeded, want diagnostic")
	}
	diag := devPreflightDiagnostic(t, err)
	if diag.Class != devDiagPlacementUnavailable {
		t.Fatalf("class = %q, want %q", diag.Class, devDiagPlacementUnavailable)
	}
	if !strings.Contains(diag.RootCause, "detected 0 GPU device(s)") || !strings.Contains(diag.RootCause, "requires 1") {
		t.Fatalf("root cause = %q", diag.RootCause)
	}
	if !strings.Contains(diag.Remediation, "GPU device(s)") {
		t.Fatalf("remediation = %q", diag.Remediation)
	}
}

func assertDevPreflightFailure(t *testing.T, err error, out, errOut, wantClass string, wantRoot, wantRemediation, wantAbsent []string, wantPrereq bool) {
	t.Helper()
	if err == nil || ExitCode(err) != 1 || out != "" {
		t.Fatalf("dev err=%v exit=%d out=%q", err, ExitCode(err), out)
	}
	var env jsonErrorEnvelope
	if jerr := json.Unmarshal([]byte(errOut), &env); jerr != nil {
		t.Fatalf("stderr envelope: %v\n%s", jerr, errOut)
	}
	if env.Error.Code != ErrorCodeOperation || env.Error.ExitCode != 1 {
		t.Fatalf("envelope = %+v", env.Error)
	}
	msg := env.Error.Message
	if wantPrereq && !strings.Contains(msg, "prerequisite failed") {
		t.Fatalf("message missing prerequisite failed: %s", msg)
	}
	if !strings.Contains(msg, "class="+wantClass) {
		t.Fatalf("message missing class=%s: %s", wantClass, msg)
	}
	if !strings.Contains(msg, "root cause:") || !strings.Contains(msg, "remediation:") {
		t.Fatalf("message missing root cause/remediation: %s", msg)
	}
	for _, want := range wantRoot {
		if !strings.Contains(msg, want) {
			t.Fatalf("message missing root %q: %s", want, msg)
		}
	}
	for _, want := range wantRemediation {
		if !strings.Contains(msg, want) {
			t.Fatalf("message missing remediation %q: %s", want, msg)
		}
	}
	for _, absent := range wantAbsent {
		if strings.Contains(msg, absent) || strings.Contains(errOut, absent) || strings.Contains(out, absent) {
			t.Fatalf("output leaked %q: msg=%s stderr=%s", absent, msg, errOut)
		}
	}
}

func TestDevPreflightDiagnosticClassesEndToEnd(t *testing.T) {
	t.Run("docker CLI missing", func(t *testing.T) {
		saveDevPreflightSeams(t)
		file := placedTestProject(t)
		devDockerLookPath = func(string) (string, error) {
			return "", &exec.Error{Name: "docker", Err: exec.ErrNotFound}
		}
		out, errOut, err := runDevOnceInProcess(t, file, "--once", "--port", "0", "--json")
		assertDevPreflightFailure(t, err, out, errOut, devDiagDockerCLIMissing,
			[]string{"docker CLI not found on PATH"}, []string{"install Docker"}, nil, true)
	})
	t.Run("daemon unreachable with secrets redacted", func(t *testing.T) {
		saveDevPreflightSeams(t)
		file := placedTestProject(t)
		bearerFixture := "e2ebearervalue987"
		t.Setenv("SANDMAN_AUTH_PASSWORD", "e2eenvpass456")
		devDockerLookPath = func(string) (string, error) { return "/usr/bin/docker", nil }
		devDockerCommand = func(_ time.Duration, _ ...string) (string, error) {
			return "Client:\n Version: 24.0.7\nCannot connect to the Docker daemon at unix:///var/run/docker.sock: Authorization: Bearer " + bearerFixture + " password=e2eplainpass123\n", errors.New("exit status 1")
		}
		out, errOut, err := runDevOnceInProcess(t, file, "--once", "--port", "0", "--json")
		assertDevPreflightFailure(t, err, out, errOut, devDiagDockerDaemonUnreachable,
			[]string{"Cannot connect to the Docker daemon", "[REDACTED]"},
			[]string{"start the Docker daemon", "ensure the image(s) are present or pullable"},
			[]string{bearerFixture, "e2eplainpass123", "e2eenvpass456"}, true)
	})
	t.Run("socket permission denied", func(t *testing.T) {
		saveDevPreflightSeams(t)
		file := placedTestProject(t)
		devDockerLookPath = func(string) (string, error) { return "/usr/bin/docker", nil }
		devDockerCommand = func(_ time.Duration, _ ...string) (string, error) {
			return "Got permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock: dial unix /var/run/docker.sock: connect: permission denied\n", errors.New("exit status 1")
		}
		out, errOut, err := runDevOnceInProcess(t, file, "--once", "--port", "0", "--json")
		assertDevPreflightFailure(t, err, out, errOut, devDiagDockerSocketPermission,
			[]string{"permission denied"}, []string{"Docker socket"}, nil, true)
	})
	t.Run("image missing offline", func(t *testing.T) {
		saveDevPreflightSeams(t)
		file := placedTestProject(t)
		devDockerCheck = func() error { return nil }
		devDockerCommand = func(_ time.Duration, args ...string) (string, error) {
			if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
				return "Error response from daemon: No such image: python:3.12-slim\n", errors.New("exit status 1")
			}
			if len(args) >= 2 && args[0] == "manifest" && args[1] == "inspect" {
				return "dial tcp: lookup registry-1.docker.io: no such host\n", errors.New("exit status 1")
			}
			t.Fatalf("unexpected docker args: %v", args)
			return "", nil
		}
		out, errOut, err := runDevOnceInProcess(t, file, "--once", "--port", "0", "--json")
		assertDevPreflightFailure(t, err, out, errOut, devDiagDockerImageMissing,
			[]string{"python:3.12-slim", "registry-1.docker.io", "no such host"},
			[]string{"docker pull python:3.12-slim"}, nil, true)
	})
	t.Run("registry unavailable", func(t *testing.T) {
		saveDevPreflightSeams(t)
		file := placedTestProject(t)
		devDockerCheck = func() error { return nil }
		devDockerCommand = func(_ time.Duration, args ...string) (string, error) {
			if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
				return "Error response from daemon: No such image: python:3.12-slim\n", errors.New("exit status 1")
			}
			if len(args) >= 2 && args[0] == "manifest" && args[1] == "inspect" {
				return "Error response from daemon: Get \"https://registry-1.docker.io/v2/\": unauthorized: authentication required\n", errors.New("exit status 1")
			}
			t.Fatalf("unexpected docker args: %v", args)
			return "", nil
		}
		out, errOut, err := runDevOnceInProcess(t, file, "--once", "--port", "0", "--json")
		assertDevPreflightFailure(t, err, out, errOut, devDiagDockerRegistryUnavailable,
			[]string{"unauthorized"}, []string{"credentials", "pre-pull python:3.12-slim"}, nil, true)
	})
	t.Run("placement unavailable", func(t *testing.T) {
		saveDevPreflightSeams(t)
		file := writeGPUPlacementProject(t)
		devDockerCheck = func() error { return nil }
		devDockerImageCheck = func(string) error { return nil }
		devAvailableGPUCount = func() int { return 0 }
		out, errOut, err := runDevOnceInProcess(t, file, "--once", "--port", "0", "--json")
		assertDevPreflightFailure(t, err, out, errOut, devDiagPlacementUnavailable,
			[]string{"detected 0 GPU device(s)", "requires 1"},
			[]string{"GPU device(s)"}, nil, true)
	})
	t.Run("port occupied", func(t *testing.T) {
		proj := initProcessProject(t, "python-etl")
		ln, lerr := net.Listen("tcp", "127.0.0.1:0")
		if lerr != nil {
			t.Fatal(lerr)
		}
		defer ln.Close()
		busy := ln.Addr().(*net.TCPAddr).Port
		out, errOut, err := runDevOnceInProcess(t, filepath.Join(proj, "sandman.yaml"),
			"--once", "--runner", "process", "--port", strconv.Itoa(busy), "--json")
		assertDevPreflightFailure(t, err, out, errOut, devDiagPortInUse,
			[]string{"address already in use"},
			[]string{"--port", "ephemeral"}, nil, false)
	})
	t.Run("worker port occupied", func(t *testing.T) {
		saveDevPreflightSeams(t)
		file := placedTestProject(t)
		devDockerCheck = func() error { return nil }
		devDockerImageCheck = func(string) error { return nil }
		ln, lerr := net.Listen("tcp", "127.0.0.1:0")
		if lerr != nil {
			t.Fatal(lerr)
		}
		defer ln.Close()
		busy := ln.Addr().(*net.TCPAddr).Port
		out, errOut, err := runDevOnceInProcess(t, file, "--once", "--port", "0", "--worker-port", strconv.Itoa(busy), "--json")
		assertDevPreflightFailure(t, err, out, errOut, devDiagPortInUse,
			[]string{"address already in use"},
			[]string{"--worker-port", "ephemeral"}, nil, false)
	})
}

func TestDevMatchDockerRuntimeFailureMarkers(t *testing.T) {
	cases := []struct {
		name      string
		output    string
		err       error
		wantClass string
		wantMatch bool
	}{
		{
			name:      "socket permission while trying",
			output:    "permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock",
			wantClass: devDiagDockerSocketPermission,
			wantMatch: true,
		},
		{
			name:      "socket got permission denied",
			output:    "Got permission denied while trying to connect to the Docker daemon socket",
			wantClass: devDiagDockerSocketPermission,
			wantMatch: true,
		},
		{
			name:      "socket connect permission denied",
			output:    "dial unix /var/run/docker.sock: connect: permission denied",
			wantClass: devDiagDockerSocketPermission,
			wantMatch: true,
		},
		{
			name:      "socket docker.sock permission denied",
			output:    "open /var/run/docker.sock: permission denied",
			wantClass: devDiagDockerSocketPermission,
			wantMatch: true,
		},
		{
			name:      "permission marker wins over unreachable marker",
			output:    "Cannot connect to the Docker daemon; docker.sock: permission denied",
			wantClass: devDiagDockerSocketPermission,
			wantMatch: true,
		},
		{
			name:      "cannot connect daemon",
			output:    "Cannot connect to the Docker daemon at unix:///var/run/docker.sock",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "is daemon running case insensitive",
			output:    "is the DOCKER daemon RUNNING?",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "error during connect",
			output:    "error during connect: Get http://docker/v1.43/version",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "failed to connect api",
			output:    "failed to connect to the Docker API",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "connection refused",
			output:    "dial tcp 127.0.0.1:2375: connect: connection refused",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "connection reset",
			output:    "read tcp 127.0.0.1:2375: connection reset by peer",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "dial unix missing socket",
			output:    "dial unix /var/run/docker.sock: connect: no such file or directory",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "context deadline exceeded",
			output:    "context deadline exceeded",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "client timeout exceeded",
			output:    "Client.Timeout exceeded while awaiting headers",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "io timeout",
			output:    "i/o timeout",
			wantClass: devDiagDockerDaemonUnreachable,
			wantMatch: true,
		},
		{
			name:      "CLI missing in command output",
			output:    `exec: "docker": executable file not found in $PATH`,
			err:       errors.New("exit status 1"),
			wantClass: devDiagDockerCLIMissing,
			wantMatch: true,
		},
		{
			name:      "CLI missing in error value",
			err:       exec.ErrNotFound,
			wantClass: devDiagDockerCLIMissing,
			wantMatch: true,
		},
		{
			name:      "unmatched output",
			output:    "some completely unrelated failure",
			err:       errors.New("exit status 1"),
			wantMatch: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			class, summary, matched := devMatchDockerRuntimeFailure(tc.output, tc.err)
			if matched != tc.wantMatch {
				t.Fatalf("matched = %t, want %t (class=%q summary=%q)", matched, tc.wantMatch, class, summary)
			}
			if !matched {
				if class != "" || summary != "" {
					t.Fatalf("unmatched result class=%q summary=%q, want empty", class, summary)
				}
				return
			}
			if class != tc.wantClass {
				t.Fatalf("class = %q, want %q", class, tc.wantClass)
			}
			if strings.TrimSpace(summary) == "" {
				t.Fatal("matched diagnostic has empty summary")
			}
		})
	}
}

func TestDevDockerRuntimeCLIOutputAndFallback(t *testing.T) {
	t.Run("CLI removed after PATH lookup", func(t *testing.T) {
		saveDevPreflightSeams(t)
		devDockerLookPath = func(string) (string, error) { return "/usr/bin/docker", nil }
		devDockerCommand = func(time.Duration, ...string) (string, error) {
			return `exec: "docker": executable file not found in $PATH`, errors.New("exit status 1")
		}
		diag := devPreflightDiagnostic(t, devCheckDockerRuntime())
		if diag.Class != devDiagDockerCLIMissing {
			t.Fatalf("class = %q, want %q", diag.Class, devDiagDockerCLIMissing)
		}
		if !strings.Contains(diag.RootCause, "executable file not found") {
			t.Fatalf("root cause = %q", diag.RootCause)
		}
		if !strings.Contains(diag.Remediation, "install Docker") || !strings.Contains(diag.Remediation, "PATH") {
			t.Fatalf("remediation = %q", diag.Remediation)
		}
	})
	t.Run("unclassified failure defaults to daemon unreachable", func(t *testing.T) {
		saveDevPreflightSeams(t)
		devDockerLookPath = func(string) (string, error) { return "/usr/bin/docker", nil }
		devDockerCommand = func(time.Duration, ...string) (string, error) {
			return "totally new failure mode\n", errors.New("exit status 2")
		}
		diag := devPreflightDiagnostic(t, devCheckDockerRuntime())
		if diag.Class != devDiagDockerDaemonUnreachable {
			t.Fatalf("class = %q, want %q", diag.Class, devDiagDockerDaemonUnreachable)
		}
		if !strings.Contains(diag.RootCause, "totally new failure mode") {
			t.Fatalf("root cause = %q", diag.RootCause)
		}
		if !strings.Contains(diag.Remediation, "start the Docker daemon") {
			t.Fatalf("remediation = %q", diag.Remediation)
		}
	})
}

func TestDevDockerImageEdgeCases(t *testing.T) {
	t.Run("empty image skips docker", func(t *testing.T) {
		saveDevPreflightSeams(t)
		devDockerCommand = func(time.Duration, ...string) (string, error) {
			t.Fatal("docker command must not run for an empty image")
			return "", nil
		}
		for _, image := range []string{"", "   "} {
			if err := devCheckDockerImage(image); err != nil {
				t.Fatalf("devCheckDockerImage(%q) = %v, want nil", image, err)
			}
		}
	})
	t.Run("manifest runtime failure classified", func(t *testing.T) {
		saveDevPreflightSeams(t)
		devDockerCommand = func(_ time.Duration, args ...string) (string, error) {
			if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
				return "Error response from daemon: No such image: python:3.12-slim\n", errors.New("exit status 1")
			}
			if len(args) >= 2 && args[0] == "manifest" && args[1] == "inspect" {
				return "Cannot connect to the Docker daemon at unix:///var/run/docker.sock\n", errors.New("exit status 1")
			}
			t.Fatalf("unexpected docker args: %v", args)
			return "", nil
		}
		diag := devPreflightDiagnostic(t, devCheckDockerImage("python:3.12-slim"))
		if diag.Class != devDiagDockerDaemonUnreachable {
			t.Fatalf("class = %q, want %q", diag.Class, devDiagDockerDaemonUnreachable)
		}
		if !strings.Contains(diag.RootCause, "Cannot connect to the Docker daemon") {
			t.Fatalf("root cause = %q", diag.RootCause)
		}
		if !strings.Contains(diag.Remediation, "start the Docker daemon") {
			t.Fatalf("remediation = %q", diag.Remediation)
		}
	})
	t.Run("manifest empty failure falls back to inspect root", func(t *testing.T) {
		saveDevPreflightSeams(t)
		devDockerCommand = func(_ time.Duration, args ...string) (string, error) {
			if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
				return "Error response from daemon: No such image: python:3.12-slim\n", errors.New("exit status 1")
			}
			if len(args) >= 2 && args[0] == "manifest" && args[1] == "inspect" {
				return "", errors.New("")
			}
			t.Fatalf("unexpected docker args: %v", args)
			return "", nil
		}
		diag := devPreflightDiagnostic(t, devCheckDockerImage("python:3.12-slim"))
		if diag.Class != devDiagDockerRegistryUnavailable {
			t.Fatalf("class = %q, want %q", diag.Class, devDiagDockerRegistryUnavailable)
		}
		if !strings.Contains(diag.RootCause, "No such image: python:3.12-slim") {
			t.Fatalf("root cause = %q, want inspect fallback", diag.RootCause)
		}
	})
	t.Run("registry failure redacts secrets and bounds root", func(t *testing.T) {
		saveDevPreflightSeams(t)
		const leaked = "imageedgeSecret777"
		devDockerCommand = func(_ time.Duration, args ...string) (string, error) {
			if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
				return "Error response from daemon: No such image: python:3.12-slim\n", errors.New("exit status 1")
			}
			if len(args) >= 2 && args[0] == "manifest" && args[1] == "inspect" {
				return "Error response from daemon: Get \"https://user:" + leaked + "@registry.example/v2/\": unauthorized\n", errors.New("exit status 1")
			}
			t.Fatalf("unexpected docker args: %v", args)
			return "", nil
		}
		diag := devPreflightDiagnostic(t, devCheckDockerImage("python:3.12-slim"))
		if diag.Class != devDiagDockerRegistryUnavailable {
			t.Fatalf("class = %q", diag.Class)
		}
		if strings.Contains(diag.String(), leaked) {
			t.Fatalf("diagnostic leaked secret: %s", diag.String())
		}
		if !strings.Contains(diag.RootCause, "[REDACTED]") {
			t.Fatalf("root cause missing redaction marker: %q", diag.RootCause)
		}
		if len([]rune(diag.RootCause)) > devRootCauseMaxRunes {
			t.Fatalf("root cause length = %d", len([]rune(diag.RootCause)))
		}
	})
}

func TestDevRegistryFailureIsOfflineMarkers(t *testing.T) {
	offline := []string{
		"dial tcp: lookup registry-1.docker.io: no such host",
		"Temporary failure in name resolution",
		"server misbehaving",
		"network is unreachable",
		"no route to host",
		"dial tcp 10.0.0.1:443: connect: connection refused",
		"dial tcp 10.0.0.1:443: i/o timeout",
		"proxyconnect tcp: dial tcp: connection refused",
		"context deadline exceeded",
		"Client.Timeout exceeded while awaiting headers",
		"net/http: TLS handshake timeout",
		"read tcp: connection reset by peer",
		"unexpected EOF",
		"registry marked offline",
	}
	for _, marker := range offline {
		if !devRegistryFailureIsOffline(marker, errors.New("exit status 1")) {
			t.Errorf("devRegistryFailureIsOffline(%q) = false, want true", marker)
		}
	}
	notOffline := []string{
		"Error response from daemon: unauthorized: authentication required",
		"Error response from daemon: manifest unknown",
		"denied: requested access to the resource is denied",
	}
	for _, marker := range notOffline {
		if devRegistryFailureIsOffline(marker, errors.New("exit status 1")) {
			t.Errorf("devRegistryFailureIsOffline(%q) = true, want false", marker)
		}
	}
}

func TestDevSanitizeDockerRootCause(t *testing.T) {
	t.Run("empty input", func(t *testing.T) {
		if got := devSanitizeDockerRootCause("", nil); got != "" {
			t.Fatalf("root cause = %q, want empty", got)
		}
		if got := devSanitizeDockerRootCause(" \n\t\r\n", nil); got != "" {
			t.Fatalf("whitespace root cause = %q, want empty", got)
		}
	})
	t.Run("error fallback when output is only noise", func(t *testing.T) {
		got := devSanitizeDockerRootCause("Client:\n Version: 24.0.7\n API version: 1.43\n", errors.New("cannot connect to the Docker daemon"))
		if !strings.Contains(got, "cannot connect to the Docker daemon") {
			t.Fatalf("root cause = %q", got)
		}
		if strings.Contains(got, "Version:") || strings.Contains(got, "API version:") {
			t.Fatalf("root cause kept noise: %q", got)
		}
	})
	t.Run("keeps last four meaningful lines", func(t *testing.T) {
		got := devSanitizeDockerRootCause("firstline1\nsecondline2\nthirdline3\nfourthline4\nfifthline5\n", nil)
		if strings.Contains(got, "firstline1") {
			t.Fatalf("root cause kept earliest line: %q", got)
		}
		for _, want := range []string{"secondline2", "thirdline3", "fourthline4", "fifthline5"} {
			if !strings.Contains(got, want) {
				t.Fatalf("root cause missing %q: %q", want, got)
			}
		}
	})
	t.Run("normalizes CRLF and multiline to single line", func(t *testing.T) {
		got := devSanitizeDockerRootCause("Cannot connect\r\nline2\rline3\n", nil)
		if strings.ContainsAny(got, "\r\n") {
			t.Fatalf("root cause contains newline: %q", got)
		}
		if !strings.Contains(got, "Cannot connect | line2 | line3") {
			t.Fatalf("root cause = %q", got)
		}
	})
	t.Run("bounds runes without splitting UTF-8", func(t *testing.T) {
		got := devSanitizeDockerRootCause(strings.Repeat("é", 500), nil)
		if !utf8.ValidString(got) {
			t.Fatalf("root cause is not valid UTF-8: %q", got)
		}
		if n := len([]rune(got)); n > devRootCauseMaxRunes {
			t.Fatalf("root cause rune length = %d, want <= %d", n, devRootCauseMaxRunes)
		}
		if !strings.HasSuffix(got, "...") {
			t.Fatalf("root cause not truncated with ellipsis: %q", got)
		}
	})
	t.Run("redacts secret shapes individually", func(t *testing.T) {
		apiPrefix := "API"
		apiKeyVal := "envAPI" + "Key106"
		apikeyVal := "envAPI" + "KEY107"
		cases := []struct {
			name   string
			input  string
			secret string
		}{
			{"url userinfo", "Cannot connect https://user:urlSecret111@registry.example/v2/", "urlSecret111"},
			{"json auth", `Cannot connect {"auth":"jsonSecret222"}`, "jsonSecret222"},
			{"password flag", "Cannot connect --password flagSecret333", "flagSecret333"},
			{"password flag equals", "Cannot connect --password=eqSecret444", "eqSecret444"},
			{"token flag", "Cannot connect --token tokenSecret555", "tokenSecret555"},
			{"secret key flag", "Cannot connect --secret-key secretKeySecret666", "secretKeySecret666"},
			{"access key flag", "Cannot connect --access-key accessSecret777", "accessSecret777"},
			{"auth flag", "Cannot connect --auth authSecret888", "authSecret888"},
			{"identity token flag", "Cannot connect --identity-token identitySecret999", "identitySecret999"},
			{"api key flag", "Cannot connect --api-key apiSecret101", "apiSecret101"},
			{"docker password env", "Cannot connect DOCKER_PASSWORD=envPass102", "envPass102"},
			{"token env", "Cannot connect TOKEN=envToken103", "envToken103"},
			{"secret env", "Cannot connect SECRET=envSecret104", "envSecret104"},
			{"secret key env", "Cannot connect SECRET_KEY=envSecretKey105", "envSecretKey105"},
			{"api key env", "Cannot connect " + apiPrefix + "_KEY=" + apiKeyVal, apiKeyVal},
			{"apikey env", "Cannot connect " + apiPrefix + "KEY=" + apikeyVal, apikeyVal},
			{"access key env", "Cannot connect ACCESS_KEY=envAccess108", "envAccess108"},
			{"private key env", "Cannot connect PRIVATE_KEY=envPrivate109", "envPrivate109"},
			{"credential env", "Cannot connect CREDENTIAL=envCredential110", "envCredential110"},
			{"auth config env", "Cannot connect AUTH_CONFIG=envAuthConfig111", "envAuthConfig111"},
			{"auth env", "Cannot connect AUTH=envAuth112", "envAuth112"},
			{"bearer header", "Cannot connect Authorization: Bearer bearerSecret113", "bearerSecret113"},
			{"sandman auth password", "Cannot connect SANDMAN_AUTH_PASSWORD=sandmanPass114", "sandmanPass114"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := devSanitizeDockerRootCause(tc.input, errors.New("exit status 1"))
				if strings.Contains(got, tc.secret) {
					t.Fatalf("root cause leaked %q: %q", tc.secret, got)
				}
				if !strings.Contains(got, "[REDACTED]") {
					t.Fatalf("root cause missing redaction marker: %q", got)
				}
				if n := len([]rune(got)); n > devRootCauseMaxRunes {
					t.Fatalf("root cause rune length = %d, want <= %d", n, devRootCauseMaxRunes)
				}
			})
		}
	})
}

func TestDevAsPrerequisiteDiagnosticNormalization(t *testing.T) {
	t.Run("nil error", func(t *testing.T) {
		diag := devAsPrerequisiteDiagnostic(nil)
		if diag == nil {
			t.Fatal("devAsPrerequisiteDiagnostic(nil) = nil")
		}
		if diag.Class != "" || diag.Summary != "" || diag.RootCause != "" || diag.Remediation != "" {
			t.Fatalf("unexpected diagnostic: %+v", diag)
		}
		if diag.String() != "class=" || diag.Error() != "class=" {
			t.Fatalf("String=%q Error=%q, want class= for zero diagnostic", diag.String(), diag.Error())
		}
	})
	t.Run("nil receiver string", func(t *testing.T) {
		var diag *devPrerequisiteDiagnostic
		if diag.String() != "" || diag.Error() != "" {
			t.Fatalf("nil diagnostic String=%q Error=%q", diag.String(), diag.Error())
		}
	})
	t.Run("generic error maps to daemon with sanitized root", func(t *testing.T) {
		const secret = "genericSecretValue"
		diag := devAsPrerequisiteDiagnostic(errors.New("cannot connect to docker; token=" + secret))
		if diag.Class != devDiagDockerDaemonUnreachable {
			t.Fatalf("class = %q, want %q", diag.Class, devDiagDockerDaemonUnreachable)
		}
		if strings.Contains(diag.String(), secret) {
			t.Fatalf("diagnostic leaked secret: %s", diag.String())
		}
		if !strings.Contains(diag.RootCause, "[REDACTED]") {
			t.Fatalf("root cause missing redaction: %q", diag.RootCause)
		}
		if !strings.Contains(diag.Remediation, "start the Docker daemon") {
			t.Fatalf("remediation = %q", diag.Remediation)
		}
		if len([]rune(diag.RootCause)) > devRootCauseMaxRunes {
			t.Fatalf("root cause rune length = %d", len([]rune(diag.RootCause)))
		}
	})
	t.Run("wrapped diagnostic copied and redacted without mutating original", func(t *testing.T) {
		orig := &devPrerequisiteDiagnostic{
			Class:       devDiagDockerSocketPermission,
			Summary:     "container runtime unavailable: docker socket permission denied",
			RootCause:   "line one\nline two password=wrappedSecret",
			Remediation: "grant access",
		}
		got := devAsPrerequisiteDiagnostic(errors.Join(errors.New("outer"), fmt.Errorf("inner: %w", orig)))
		if got == orig {
			t.Fatal("devAsPrerequisiteDiagnostic returned original pointer")
		}
		if got.Class != orig.Class || got.Summary != orig.Summary || got.Remediation != orig.Remediation {
			t.Fatalf("copy changed fields: got=%+v orig=%+v", got, orig)
		}
		if strings.Contains(got.RootCause, "wrappedSecret") || strings.ContainsAny(got.RootCause, "\r\n") {
			t.Fatalf("copied root cause not sanitized: %q", got.RootCause)
		}
		if got.RootCause != "line one line two password=[REDACTED]" {
			t.Fatalf("copied root cause = %q", got.RootCause)
		}
		if strings.Contains(orig.RootCause, "[REDACTED]") {
			t.Fatalf("original root cause mutated: %q", orig.RootCause)
		}
	})
}

func TestDevWorkerPrerequisiteErrorComposition(t *testing.T) {
	diag := &devPrerequisiteDiagnostic{
		Class:       devDiagDockerImageMissing,
		Summary:     "docker image img:1 is not available locally and the registry is unreachable",
		RootCause:   "dial tcp: lookup registry: no such host",
		Remediation: "pull img:1",
	}
	cases := []struct {
		name         string
		err          error
		labels       []string
		images       []string
		daemonSuffix bool
		wantContains []string
		wantAbsent   []string
	}{
		{
			name:         "labels images and daemon suffix",
			err:          diag,
			labels:       []string{"cpu", "gpu"},
			images:       []string{"img:1", "img:2"},
			daemonSuffix: true,
			wantContains: []string{
				"prerequisite failed",
				"placement labels=cpu,gpu",
				"images=img:1,img:2",
				"class=" + devDiagDockerImageMissing,
				"root cause: dial tcp",
				"start the Docker daemon",
				"ensure the image(s) are present or pullable",
			},
		},
		{
			name:         "no labels defaults to GPU request",
			err:          diag,
			images:       []string{"img:1"},
			daemonSuffix: false,
			wantContains: []string{"GPU request", "images=img:1", "ensure the image(s)"},
			wantAbsent:   []string{"placement labels=", "start the Docker daemon"},
		},
		{
			name:         "placement diagnostic overrides suffix",
			err:          &devPrerequisiteDiagnostic{Class: devDiagPlacementUnavailable, Summary: "no compatible local placement worker", RootCause: "detected 0 GPU device(s)", Remediation: "use GPU host"},
			labels:       []string{"gpu"},
			daemonSuffix: true,
			wantContains: []string{"class=" + devDiagPlacementUnavailable, "fix the placement requirement"},
			wantAbsent:   []string{"start the Docker daemon", "ensure the image(s)"},
		},
		{
			name:         "generic error secret redacted",
			err:          errors.New("failed with token=workerSecretValue"),
			labels:       []string{"gpu"},
			daemonSuffix: true,
			wantContains: []string{"class=" + devDiagDockerDaemonUnreachable, "root cause:", "remediation:", "[REDACTED]"},
			wantAbsent:   []string{"workerSecretValue"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			derr := devWorkerPrerequisiteError(tc.err, tc.labels, tc.images, tc.daemonSuffix)
			if derr == nil {
				t.Fatal("devWorkerPrerequisiteError returned nil")
			}
			if derr.code != ErrorCodeOperation || derr.exitCode != 1 {
				t.Fatalf("code=%q exit=%d, want operation/1", derr.code, derr.exitCode)
			}
			msg := derr.Error()
			for _, want := range tc.wantContains {
				if !strings.Contains(msg, want) {
					t.Fatalf("message missing %q: %s", want, msg)
				}
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(msg, absent) {
					t.Fatalf("message unexpectedly contains %q: %s", absent, msg)
				}
			}
		})
	}
}

func TestDevPreflightHumanErrorPath(t *testing.T) {
	saveDevPreflightSeams(t)
	file := placedTestProject(t)
	const secret = "humanPathSecret555"
	t.Setenv("SANDMAN_AUTH_PASSWORD", secret)
	devDockerLookPath = func(string) (string, error) { return "/usr/bin/docker", nil }
	devDockerCommand = func(time.Duration, ...string) (string, error) {
		return "Cannot connect to the Docker daemon; password=" + secret + "\n", errors.New("exit status 1")
	}
	out, errOut, err := runDevOnceInProcess(t, file, "--once", "--port", "0")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("err=%v exit=%d out=%q", err, ExitCode(err), out)
	}
	if strings.Contains(errOut, secret) || strings.Contains(out, secret) {
		t.Fatalf("human error path leaked secret: %q", errOut)
	}
	for _, want := range []string{
		"sandman:",
		"prerequisite failed",
		"class=" + devDiagDockerDaemonUnreachable,
		"root cause:",
		"remediation:",
		"start the Docker daemon",
		"ensure the image(s) are present or pullable",
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("human error missing %q: %s", want, errOut)
		}
	}
}
