package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"sandman/client"
)

type jobReproExit struct{ code int }

func runJobReproCLI(t *testing.T, srv *httptest.Server, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	oldAddr, oldExit := addr, exitFunc
	oldStdout, oldStderr := os.Stdout, os.Stderr
	outF, err := os.CreateTemp(t.TempDir(), "stdout-")
	if err != nil {
		t.Fatal(err)
	}
	errF, err := os.CreateTemp(t.TempDir(), "stderr-")
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outF, errF
	addr = strings.TrimPrefix(srv.URL, "http://")
	authUser, authPass = "", ""
	exitFunc = func(c int) { panic(jobReproExit{code: c}) }
	defer func() {
		os.Stdout, os.Stderr = oldStdout, oldStderr
		exitFunc, addr = oldExit, oldAddr
		_ = os.Remove(outF.Name())
		_ = os.Remove(errF.Name())
	}()

	jobCmd := &cobra.Command{Use: "job"}
	registerJobReproCommands(jobCmd)
	root := &cobra.Command{Use: "sandman", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(jobCmd)
	root.SetOut(os.Stdout)
	root.SetErr(os.Stderr)
	root.SetArgs(append([]string{"job"}, args...))
	code = 0
	func() {
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(jobReproExit); ok {
					code = e.code
					return
				}
				panic(r)
			}
		}()
		if err := root.Execute(); err != nil {
			t.Fatalf("execute job %v: %v", args, err)
		}
	}()
	if err := outF.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errF.Close(); err != nil {
		t.Fatal(err)
	}
	outB, err := os.ReadFile(outF.Name())
	if err != nil {
		t.Fatal(err)
	}
	errB, err := os.ReadFile(errF.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(outB), string(errB), code
}

func jobReproTestServer(t *testing.T, lastFailedOnly *bool) *httptest.Server {
	t.Helper()
	export := client.ReproduceManifest{
		SchemaVersion: client.ReproduceSchemaVersion,
		ExportedAt:    "2026-12-16T00:00:00Z",
		Manifest: client.ReproducibilityManifest{
			SchemaVersion: client.ManifestSchemaVersion, ID: "mid", JobID: "j1",
			Pipeline: "p", PipelineVersion: 1, State: "failure",
			Inputs: []client.ManifestInput{{Key: "in", Repo: "r", Branch: "master", Commit: "c1"}},
			Image:  "alpine", ImageDigest: new("sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"),
			Worker:       client.ManifestWorker{Identity: "node", Kind: "daemon"},
			Attempts:     []client.ManifestAttempt{{Number: 1, JobID: "j1", State: "failure"}},
			Transform:    client.ManifestTransform{Hash: "h"},
			OutputCommit: "out1",
			Timestamps:   client.ManifestTimestamps{Finished: "2026-12-16T00:00:00Z"},
		},
		MissingFields: []string{},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/jobs/j1/reproduce":
			_ = json.NewEncoder(w).Encode(export)
		case r.Method == "POST" && r.URL.Path == "/api/v1/jobs/j1/replay":
			var body struct {
				FailedOnly bool `json:"failedOnly"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if lastFailedOnly != nil {
				*lastFailedOnly = body.FailedOnly
			}
			mode := client.ReplayModeFull
			if body.FailedOnly {
				mode = client.ReplayModeFailedOnly
			}
			_ = json.NewEncoder(w).Encode(client.ReplayResult{
				JobID: "r1", Pipeline: "p", State: "queued", ReplayOf: "j1", Mode: mode,
				OutputBranch: "replay-j1", Attempt: 2, Replayed: 1, Skipped: 1,
			})
		case r.Method == "POST" && r.URL.Path == "/api/v1/jobs/jfail/replay":
			_ = json.NewEncoder(w).Encode(client.ReplayResult{
				JobID: "rf", Pipeline: "p", State: "queued", ReplayOf: "jfail", Mode: client.ReplayModeFull,
			})
		case r.Method == "POST" && r.URL.Path == "/api/v1/jobs/jdedup/replay":
			_ = json.NewEncoder(w).Encode(client.ReplayResult{
				JobID: "rd", Pipeline: "p", State: "success", ReplayOf: "jdedup", Mode: client.ReplayModeFull,
				Deduplicated: true, Attempt: 2,
			})
		case r.Method == "POST" && r.URL.Path == "/api/v1/jobs/jnone/replay":
			_ = json.NewEncoder(w).Encode(client.ReplayResult{
				ReplayOf: "jnone", Mode: client.ReplayModeFailedOnly,
				Unreplayable: 1, UnreplayableReasons: []string{"datum d1: recorded outcome is unavailable"},
			})
		case r.Method == "GET" && r.URL.Path == "/api/v1/jobs/r1/wait":
			_ = json.NewEncoder(w).Encode(client.Job{ID: "r1", Pipeline: "p", State: "success", OutputCommit: "rout"})
		case r.Method == "GET" && r.URL.Path == "/api/v1/jobs/rf/wait":
			_ = json.NewEncoder(w).Encode(client.Job{ID: "rf", Pipeline: "p", State: "failure", Reason: "exit 1"})
		case r.Method == "GET" && r.URL.Path == "/api/v1/jobs/rd/wait":
			_ = json.NewEncoder(w).Encode(client.Job{ID: "rd", Pipeline: "p", State: "success"})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestJobReproduceCLIStdoutAndAtomicExport(t *testing.T) {
	srv := jobReproTestServer(t, nil)
	defer srv.Close()

	// stdout mode (no --export)
	out, errOut, code := runJobReproCLI(t, srv, "reproduce", "j1")
	if code != 0 {
		t.Fatalf("reproduce exit = %d, stderr=%s", code, errOut)
	}
	var got client.ReproduceManifest
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout manifest is not valid JSON: %v\n%s", err, out)
	}
	if got.SchemaVersion != client.ReproduceSchemaVersion || got.Manifest.JobID != "j1" {
		t.Fatalf("stdout manifest = %+v", got)
	}

	// --export - writes the same JSON to stdout.
	outDash, _, code := runJobReproCLI(t, srv, "reproduce", "j1", "--export", "-")
	if code != 0 || !strings.Contains(outDash, `"jobId": "j1"`) {
		t.Fatalf("export - output = %q code=%d", outDash, code)
	}

	// --export path writes atomically (no leftover temp files) and can
	// overwrite an existing file.
	dir := filepath.Join(t.TempDir(), "nested")
	dest := filepath.Join(dir, "manifest.json")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath, errOut, code := runJobReproCLI(t, srv, "reproduce", "j1", "--export", dest)
	if code != 0 {
		t.Fatalf("reproduce --export exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(outPath, "wrote "+dest) || !strings.Contains(outPath, "schemaVersion 1") {
		t.Fatalf("export confirmation = %q", outPath)
	}
	b, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	var fileManifest client.ReproduceManifest
	if err := json.Unmarshal(b, &fileManifest); err != nil {
		t.Fatalf("exported file is not valid JSON: %v", err)
	}
	if fileManifest.SchemaVersion != 1 || fileManifest.Manifest.JobID != "j1" {
		t.Fatalf("exported file = %+v", fileManifest)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("atomic export left temp file %q", e.Name())
		}
	}
}

func TestJobReplayCLIStatusAndSummary(t *testing.T) {
	var lastFailedOnly bool
	srv := jobReproTestServer(t, &lastFailedOnly)
	defer srv.Close()

	out, errOut, code := runJobReproCLI(t, srv, "replay", "j1")
	if code != 0 {
		t.Fatalf("replay exit = %d stderr=%s", code, errOut)
	}
	if lastFailedOnly {
		t.Fatal("default replay sent failedOnly=true")
	}
	for _, want := range []string{"replayed job r1", "replayOf=j1", "mode=full", "state=success", "outputBranch=replay-j1", "outputCommit=rout"} {
		if !strings.Contains(out, want) {
			t.Fatalf("replay output missing %q: %s", want, out)
		}
	}

	out, errOut, code = runJobReproCLI(t, srv, "replay", "j1", "--failed-only")
	if code != 0 {
		t.Fatalf("failed-only replay exit = %d stderr=%s", code, errOut)
	}
	if !lastFailedOnly {
		t.Fatal("--failed-only did not send failedOnly=true")
	}
	if !strings.Contains(out, "mode=failed-only") || !strings.Contains(out, "replayed=1 skipped=1 unreplayable=0") {
		t.Fatalf("failed-only output = %s", out)
	}

	// Exit status reflects replay failure.
	_, errOut, code = runJobReproCLI(t, srv, "replay", "jfail")
	if code != 1 {
		t.Fatalf("failed replay exit = %d, want 1 (stderr=%s)", code, errOut)
	}
	if !strings.Contains(errOut, "rf") || !strings.Contains(errOut, "failure") {
		t.Fatalf("failed replay stderr = %q", errOut)
	}

	// Deduplicated replay exits zero and says so.
	out, errOut, code = runJobReproCLI(t, srv, "replay", "jdedup")
	if code != 0 {
		t.Fatalf("dedup replay exit = %d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "deduplicated") || !strings.Contains(out, "job rd") {
		t.Fatalf("dedup output = %s", out)
	}

	// Unreplayable items report counts/reasons and exit non-zero.
	out, errOut, code = runJobReproCLI(t, srv, "replay", "jnone", "--failed-only")
	if code != 1 {
		t.Fatalf("unreplayable replay exit = %d, want 1 (stderr=%s)", code, errOut)
	}
	if !strings.Contains(out, "replayed=0 skipped=0 unreplayable=1") || !strings.Contains(out, "datum d1") {
		t.Fatalf("unreplayable output = %s", out)
	}
	if !strings.Contains(errOut, "cannot be reconstructed") {
		t.Fatalf("unreplayable stderr = %q", errOut)
	}
}
