package cli

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
