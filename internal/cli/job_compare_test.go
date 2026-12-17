package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"sandman/client"
)

type jobCompareExit struct{ code int }

type compareFakeFailure struct {
	status int
	msg    string
}

type compareFakeServer struct {
	mu        sync.Mutex
	manifests map[string]client.JobManifest
	failures  map[string]compareFakeFailure
	requests  []string
}

func newCompareFakeServer(t *testing.T, manifests map[string]client.JobManifest, failures map[string]compareFakeFailure) (*compareFakeServer, *httptest.Server) {
	t.Helper()
	fake := &compareFakeServer{manifests: manifests, failures: failures}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.requests = append(fake.requests, r.Method+" "+r.URL.Path)
		fake.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		const prefix = "/api/v1/jobs/"
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, prefix) || !strings.HasSuffix(r.URL.Path, "/manifest") {
			http.NotFound(w, r)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/manifest")
		if fail, ok := fake.failures[id]; ok {
			w.WriteHeader(fail.status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": fail.msg})
			return
		}
		m, ok := fake.manifests[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "job not found: " + id})
			return
		}
		_ = json.NewEncoder(w).Encode(m)
	}))
	t.Cleanup(srv.Close)
	return fake, srv
}

func (f *compareFakeServer) recordedRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func runJobCompareCLI(t *testing.T, srv *httptest.Server, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	oldAddr, oldExit := addr, exitFunc
	oldStdout, oldStderr := os.Stdout, os.Stderr
	oldAuthUser, oldAuthPass := authUser, authPass
	outF, err := os.CreateTemp(t.TempDir(), "stdout-")
	if err != nil {
		t.Fatal(err)
	}
	errF, err := os.CreateTemp(t.TempDir(), "stderr-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		os.Stdout, os.Stderr = oldStdout, oldStderr
		exitFunc, addr = oldExit, oldAddr
		authUser, authPass = oldAuthUser, oldAuthPass
	}()
	os.Stdout, os.Stderr = outF, errF
	addr = strings.TrimPrefix(srv.URL, "http://")
	authUser, authPass = "", ""
	exitFunc = func(c int) { panic(jobCompareExit{code: c}) }

	jobCmd := &cobra.Command{Use: "job"}
	registerJobCompareCommands(jobCmd)
	root := &cobra.Command{Use: "sandman", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(jobCmd)
	root.SetOut(os.Stdout)
	root.SetErr(os.Stderr)
	root.SetArgs(append([]string{"job"}, args...))
	code = 0
	func() {
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(jobCompareExit); ok {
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

func compareBaseManifest(id string) client.JobManifest {
	return client.JobManifest{
		SchemaVersion:       client.ManifestSchemaVersion,
		ID:                  "manifest-" + id,
		JobID:               id,
		Pipeline:            "pipeline",
		PipelineVersion:     2,
		PipelineVersionRef:  "spec-2",
		State:               "success",
		InputBindingVersion: 1,
		Inputs: []client.ManifestInput{{
			Path: []int{0}, Key: "in", Name: "in", Repo: "repo", Branch: "master", Commit: "c1",
		}},
		InputCommits: []string{"c1"},
		Image:        "alpine:3",
		ImageDigest:  new("sha256:1111111111111111111111111111111111111111111111111111111111111111"),
		Worker:       client.ManifestWorker{Identity: "worker-1", Kind: "worker", Labels: []string{"linux", "cpu"}},
		Runtime:      client.ManifestRuntime{DaemonVersion: "0.3.17", GoVersion: "go1.26.5", OS: "linux", Arch: "amd64"},
		Transform: client.ManifestTransform{
			Hash:           "transform-hash",
			Image:          "alpine:3",
			Cmd:            []string{"sh", "-c", "echo hi"},
			Workdir:        "/work",
			User:           "1000",
			EnvNames:       []string{"ENV_A", "ENV_B"},
			SecretNames:    []string{"secret-a"},
			SecretEnvNames: []string{"SECRET_A"},
			DatumTries:     1,
			DatumTimeout:   "1m",
			JobTimeout:     "10m",
		},
		Datums: client.ManifestDatumSummary{Count: 1, Processed: 1},
		Attempts: []client.ManifestAttempt{{
			Number:   1,
			JobID:    "exec-job",
			Started:  "2026-12-16T00:00:01Z",
			Finished: "2026-12-16T00:00:05Z",
			State:    "success",
		}},
		Timestamps: client.ManifestTimestamps{
			Queued:           "2026-12-16T00:00:00Z",
			ExecutionStarted: "2026-12-16T00:00:01Z",
			Finished:         "2026-12-16T00:00:05Z",
		},
		CreatedAt:    "2026-12-16T00:00:05Z",
		OutputCommit: "out1",
	}
}

func decodeCompareReport(t *testing.T, out string) (JobCompareReport, map[string]json.RawMessage) {
	t.Helper()
	var report JobCompareReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("job compare JSON is not valid: %v\n%s", err, out)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatalf("job compare JSON map decode: %v\n%s", err, out)
	}
	return report, raw
}

func compareDiffMap(report JobCompareReport) map[string]JobCompareDifference {
	out := make(map[string]JobCompareDifference, len(report.Differences))
	for _, d := range report.Differences {
		out[d.Field] = d
	}
	return out
}

func assertKeys(t *testing.T, label string, got map[string]json.RawMessage, want ...string) {
	t.Helper()
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	sort.Strings(want)
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("%s JSON keys = %v, want %v", label, keys, want)
	}
}

func TestJobCompareSameJob(t *testing.T) {
	fake, srv := newCompareFakeServer(t, map[string]client.JobManifest{
		"j1": compareBaseManifest("j1"),
	}, nil)
	out, errOut, code := runJobCompareCLI(t, srv, "compare", "j1", "j1")
	if code != 0 {
		t.Fatalf("job compare exit = %d, stderr=%q", code, errOut)
	}
	if errOut != "" {
		t.Fatalf("job compare stderr = %q, want empty", errOut)
	}
	if !strings.Contains(out, "executions are identical") {
		t.Fatalf("same-job comparison did not report identical executions:\n%s", out)
	}
	if strings.Contains(out, "changed ") {
		t.Fatalf("same-job comparison listed changes:\n%s", out)
	}
	if !strings.Contains(out, "inputs: 1 binding(s)") {
		t.Fatalf("same-job comparison missing input summary:\n%s", out)
	}
	reqs := fake.recordedRequests()
	want := []string{"GET /api/v1/jobs/j1/manifest", "GET /api/v1/jobs/j1/manifest"}
	if strings.Join(reqs, "|") != strings.Join(want, "|") {
		t.Fatalf("requests = %v, want %v", reqs, want)
	}

	jsonOut, errOut, code := runJobCompareCLI(t, srv, "compare", "--json", "j1", "j1")
	if code != 0 || errOut != "" {
		t.Fatalf("job compare --json exit=%d stderr=%q", code, errOut)
	}
	report, raw := decodeCompareReport(t, jsonOut)
	if !report.Identical {
		t.Fatalf("report.Identical = false, differences=%+v", report.Differences)
	}
	if len(report.Differences) != 0 {
		t.Fatalf("differences = %+v, want none", report.Differences)
	}
	if report.SchemaVersion != 1 || JobCompareSchemaVersion != 1 {
		t.Fatalf("schemaVersion = %d (constant %d), want 1", report.SchemaVersion, JobCompareSchemaVersion)
	}
	if string(raw["differences"]) != "[]" {
		t.Fatalf("differences JSON = %s, want []", raw["differences"])
	}
	if report.A.JobID != "j1" || report.A.ManifestID != "manifest-j1" || report.A.JobID != report.B.JobID {
		t.Fatalf("same-job sides mismatch: A=%+v B=%+v", report.A, report.B)
	}
	if len(report.A.Inputs) != 1 || report.A.Inputs[0].Commit != "c1" {
		t.Fatalf("side A inputs = %+v", report.A.Inputs)
	}
	if len(report.A.Attempts) != 1 || report.A.Attempts[0].State != "success" {
		t.Fatalf("side A attempts = %+v", report.A.Attempts)
	}
}

func TestJobCompareIdenticalExecutionDifferentJobIdentity(t *testing.T) {
	a := compareBaseManifest("j1")
	b := compareBaseManifest("j2")
	report := CompareJobManifests(a, b)
	if !report.Identical || len(report.Differences) != 0 {
		t.Fatalf("identical execution fields reported differences: %+v", report.Differences)
	}
	if report.A.JobID == report.B.JobID || report.A.ManifestID == report.B.ManifestID {
		t.Fatalf("sides should carry their own identities: A=%s/%s B=%s/%s",
			report.A.JobID, report.A.ManifestID, report.B.JobID, report.B.ManifestID)
	}
}

func TestJobCompareDifferentInputs(t *testing.T) {
	_, srv := newCompareFakeServer(t, map[string]client.JobManifest{
		"j1": compareBaseManifest("j1"),
		"j2": func() client.JobManifest {
			m := compareBaseManifest("j2")
			m.Inputs[0].Repo = "repo2"
			m.Inputs[0].Branch = "dev"
			m.Inputs[0].Commit = "c2"
			m.InputCommits = []string{"c2"}
			return m
		}(),
	}, nil)
	out, errOut, code := runJobCompareCLI(t, srv, "compare", "j1", "j2")
	if code != 0 {
		t.Fatalf("job compare exit = %d, stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "changed inputs[0].commit: c1 -> c2") {
		t.Fatalf("input commit change not highlighted:\n%s", out)
	}
	if !strings.Contains(out, "changed inputs[0].branch: master -> dev") {
		t.Fatalf("watched branch change not highlighted:\n%s", out)
	}
	if strings.Contains(out, "executions are identical") {
		t.Fatalf("different inputs reported identical:\n%s", out)
	}

	jsonOut, _, code := runJobCompareCLI(t, srv, "compare", "--json", "j1", "j2")
	if code != 0 {
		t.Fatalf("job compare --json exit = %d", code)
	}
	report, _ := decodeCompareReport(t, jsonOut)
	if report.Identical {
		t.Fatal("report.Identical = true for different inputs")
	}
	diffs := compareDiffMap(report)
	for field, want := range map[string][2]string{
		"inputs[0].repo":   {"repo", "repo2"},
		"inputs[0].branch": {"master", "dev"},
		"inputs[0].commit": {"c1", "c2"},
		"inputCommits":     {`["c1"]`, `["c2"]`},
	} {
		d, ok := diffs[field]
		if !ok {
			t.Fatalf("missing diff %q; got %+v", field, report.Differences)
		}
		if d.A != want[0] || d.B != want[1] {
			t.Fatalf("diff %q = (%q, %q), want (%q, %q)", field, d.A, d.B, want[0], want[1])
		}
	}
}

func TestJobCompareDifferentExecution(t *testing.T) {
	newDigest := "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	_, srv := newCompareFakeServer(t, map[string]client.JobManifest{
		"j1": compareBaseManifest("j1"),
		"j2": func() client.JobManifest {
			m := compareBaseManifest("j2")
			m.PipelineVersion = 3
			m.PipelineVersionRef = "spec-3"
			m.Image = "alpine:4"
			m.ImageDigest = new(newDigest)
			m.Worker.Identity = "worker-2"
			m.Worker.Kind = "daemon"
			m.Worker.Labels = []string{"gpu"}
			m.Transform.Hash = "transform-hash-2"
			m.OutputCommit = "out2"
			m.ReplayOf = "j1"
			m.ReplayMode = "full"
			m.ReplayBranch = "replay-j1"
			return m
		}(),
	}, nil)
	out, errOut, code := runJobCompareCLI(t, srv, "compare", "--json", "j1", "j2")
	if code != 0 {
		t.Fatalf("job compare exit = %d, stderr=%q", code, errOut)
	}
	report, _ := decodeCompareReport(t, out)
	diffs := compareDiffMap(report)
	for field, want := range map[string][2]string{
		"pipelineVersion":    {"2", "3"},
		"pipelineVersionRef": {"spec-2", "spec-3"},
		"image":              {"alpine:3", "alpine:4"},
		"imageDigest":        {"sha256:1111111111111111111111111111111111111111111111111111111111111111", newDigest},
		"worker.identity":    {"worker-1", "worker-2"},
		"worker.kind":        {"worker", "daemon"},
		"worker.labels":      {`["linux","cpu"]`, `["gpu"]`},
		"transform.hash":     {"transform-hash", "transform-hash-2"},
		"outputCommit":       {"out1", "out2"},
		"replayOf":           {"(none)", "j1"},
		"replayMode":         {"(none)", "full"},
		"replayBranch":       {"(none)", "replay-j1"},
	} {
		d, ok := diffs[field]
		if !ok {
			t.Fatalf("missing diff %q; got %+v", field, report.Differences)
		}
		if d.A != want[0] || d.B != want[1] {
			t.Fatalf("diff %q = (%q, %q), want (%q, %q)", field, d.A, d.B, want[0], want[1])
		}
	}
	text, _, code := runJobCompareCLI(t, srv, "compare", "j1", "j2")
	if code != 0 {
		t.Fatalf("text compare exit = %d", code)
	}
	for _, want := range []string{"changed imageDigest:", "changed pipelineVersion: 2 -> 3", "changed worker.identity: worker-1 -> worker-2", "changed outputCommit: out1 -> out2"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text output missing %q:\n%s", want, text)
		}
	}
}

func TestJobCompareAttemptsAndTiming(t *testing.T) {
	_, srv := newCompareFakeServer(t, map[string]client.JobManifest{
		"j1": compareBaseManifest("j1"),
		"j2": func() client.JobManifest {
			m := compareBaseManifest("j2")
			m.Attempts = []client.ManifestAttempt{
				{
					Number:        1,
					JobID:         "other-job",
					Started:       "2026-12-16T00:00:02Z",
					Finished:      "2026-12-16T00:00:06Z",
					State:         "failure",
					Reason:        "exit 1",
					RetriedDatums: 2,
				},
				{
					Number:   2,
					JobID:    "exec-job",
					Started:  "2026-12-16T00:00:07Z",
					Finished: "2026-12-16T00:00:09Z",
					State:    "success",
				},
			}
			m.Timestamps.Finished = "2026-12-16T00:00:09Z"
			m.CreatedAt = "2026-12-16T00:00:09Z"
			m.Datums = client.ManifestDatumSummary{Count: 1, Processed: 1, Retried: 2, MaxTries: 2}
			return m
		}(),
	}, nil)
	out, errOut, code := runJobCompareCLI(t, srv, "compare", "--json", "j1", "j2")
	if code != 0 {
		t.Fatalf("job compare exit = %d, stderr=%q", code, errOut)
	}
	report, _ := decodeCompareReport(t, out)
	diffs := compareDiffMap(report)
	for field, want := range map[string][2]string{
		"attempts.count":            {"1", "2"},
		"attempts[0].jobId":         {"exec-job", "other-job"},
		"attempts[0].started":       {"2026-12-16T00:00:01Z", "2026-12-16T00:00:02Z"},
		"attempts[0].finished":      {"2026-12-16T00:00:05Z", "2026-12-16T00:00:06Z"},
		"attempts[0].state":         {"success", "failure"},
		"attempts[0].reason":        {"(none)", "exit 1"},
		"attempts[0].retriedDatums": {"0", "2"},
		"attempts[1].number":        {"(missing)", "2"},
		"attempts[1].state":         {"(missing)", "success"},
		"timestamps.finished":       {"2026-12-16T00:00:05Z", "2026-12-16T00:00:09Z"},
		"createdAt":                 {"2026-12-16T00:00:05Z", "2026-12-16T00:00:09Z"},
	} {
		d, ok := diffs[field]
		if !ok {
			t.Fatalf("missing diff %q; got %+v", field, report.Differences)
		}
		if d.A != want[0] || d.B != want[1] {
			t.Fatalf("diff %q = (%q, %q), want (%q, %q)", field, d.A, d.B, want[0], want[1])
		}
	}
}

func TestJobCompareErrors(t *testing.T) {
	t.Run("missing job", func(t *testing.T) {
		fake, srv := newCompareFakeServer(t, map[string]client.JobManifest{
			"j1": compareBaseManifest("j1"),
		}, nil)
		out, errOut, code := runJobCompareCLI(t, srv, "compare", "j1", "jmissing")
		if code != 1 {
			t.Fatalf("exit = %d, want 1; stderr=%q", code, errOut)
		}
		if out != "" {
			t.Fatalf("stdout = %q, want empty", out)
		}
		for _, want := range []string{"job compare", "job jmissing", "job not found"} {
			if !strings.Contains(errOut, want) {
				t.Fatalf("stderr %q missing %q", errOut, want)
			}
		}
		reqs := fake.recordedRequests()
		want := []string{
			"GET /api/v1/jobs/j1/manifest",
			"GET /api/v1/jobs/jmissing/manifest",
		}
		if strings.Join(reqs, "|") != strings.Join(want, "|") {
			t.Fatalf("requests = %v, want %v", reqs, want)
		}
	})

	t.Run("manifest unavailable", func(t *testing.T) {
		fake, srv := newCompareFakeServer(t, map[string]client.JobManifest{
			"j1": compareBaseManifest("j1"),
		}, map[string]compareFakeFailure{
			"jrun": {
				status: http.StatusBadRequest,
				msg:    "job jrun is running; its reproducibility manifest is available after it becomes terminal",
			},
		})
		out, errOut, code := runJobCompareCLI(t, srv, "compare", "jrun", "j1")
		if code != 1 {
			t.Fatalf("exit = %d, want 1; stderr=%q", code, errOut)
		}
		if out != "" {
			t.Fatalf("stdout = %q, want empty", out)
		}
		for _, want := range []string{"job compare", "job jrun", "manifest is available after it becomes terminal"} {
			if !strings.Contains(errOut, want) {
				t.Fatalf("stderr %q missing %q", errOut, want)
			}
		}
		reqs := fake.recordedRequests()
		want := []string{"GET /api/v1/jobs/jrun/manifest"}
		if strings.Join(reqs, "|") != strings.Join(want, "|") {
			t.Fatalf("requests = %v, want %v", reqs, want)
		}
	})
}

func TestJobCompareJSONShape(t *testing.T) {
	_, srv := newCompareFakeServer(t, map[string]client.JobManifest{
		"j1": compareBaseManifest("j1"),
		"j2": func() client.JobManifest {
			m := compareBaseManifest("j2")
			m.InputCommits = []string{"c2"}
			return m
		}(),
	}, nil)
	out1, errOut, code := runJobCompareCLI(t, srv, "compare", "--json", "j1", "j2")
	if code != 0 {
		t.Fatalf("job compare exit = %d, stderr=%q", code, errOut)
	}
	out2, _, code := runJobCompareCLI(t, srv, "compare", "--json", "j1", "j2")
	if code != 0 {
		t.Fatalf("second job compare exit = %d", code)
	}
	if out1 != out2 {
		t.Fatalf("JSON output is not deterministic:\n%s\n---\n%s", out1, out2)
	}

	report, raw := decodeCompareReport(t, out1)
	assertKeys(t, "report", raw, "schemaVersion", "identical", "differences", "a", "b")
	if report.SchemaVersion != 1 || report.Identical {
		t.Fatalf("schemaVersion=%d identical=%t", report.SchemaVersion, report.Identical)
	}
	var diffs []map[string]json.RawMessage
	if err := json.Unmarshal(raw["differences"], &diffs); err != nil {
		t.Fatalf("differences decode: %v", err)
	}
	if len(diffs) == 0 {
		t.Fatal("expected at least one difference")
	}
	assertKeys(t, "difference", diffs[0], "field", "a", "b")

	var sideRaw map[string]json.RawMessage
	if err := json.Unmarshal(raw["a"], &sideRaw); err != nil {
		t.Fatalf("side A decode: %v", err)
	}
	assertKeys(t, "side", sideRaw,
		"jobId", "manifestId", "pipeline", "pipelineVersion", "pipelineVersionRef",
		"state", "reason", "inputBindingVersion", "inputs", "inputCommits",
		"image", "imageDigest", "worker", "transform", "attempts", "attemptCount",
		"attemptsDigest", "attemptsTruncated", "timing", "datums", "datumResults",
		"outputCommit", "replayOf", "replayMode", "replayBranch")
	var workerRaw, transformRaw, timingRaw, datumsRaw map[string]json.RawMessage
	for name, dst := range map[string]*map[string]json.RawMessage{
		"worker": &workerRaw, "transform": &transformRaw, "timing": &timingRaw, "datums": &datumsRaw,
	} {
		if err := json.Unmarshal(sideRaw[name], dst); err != nil {
			t.Fatalf("%s decode: %v", name, err)
		}
	}
	assertKeys(t, "worker", workerRaw, "identity", "kind", "labelCount", "labelsDigest")
	assertKeys(t, "transform", transformRaw,
		"hash", "image", "cmdCount", "cmdDigest", "workdir", "user", "acceptReturnCode",
		"envNameCount", "envNamesDigest", "secretNameCount", "secretNamesDigest",
		"secretEnvNameCount", "secretEnvNamesDigest", "datumTries", "datumTimeout", "jobTimeout")
	assertKeys(t, "timing", timingRaw, "queued", "executionStarted", "finished", "createdAt")
	assertKeys(t, "datums", datumsRaw, "count", "processed", "recovered", "failed", "skipped", "retried", "maxTries")

	var inputs []map[string]json.RawMessage
	if err := json.Unmarshal(sideRaw["inputs"], &inputs); err != nil {
		t.Fatalf("inputs decode: %v", err)
	}
	if len(inputs) != 1 {
		t.Fatalf("inputs len = %d, want 1", len(inputs))
	}
	assertKeys(t, "input", inputs[0], "path", "key", "name", "repo", "branch", "commit")
	var attempts []map[string]json.RawMessage
	if err := json.Unmarshal(sideRaw["attempts"], &attempts); err != nil {
		t.Fatalf("attempts decode: %v", err)
	}
	if len(attempts) != 1 {
		t.Fatalf("attempts len = %d, want 1", len(attempts))
	}
	assertKeys(t, "attempt", attempts[0], "number", "jobId", "started", "finished", "state", "reason", "retriedDatums")
}

func TestJobCompareSummarizesLargeMetadata(t *testing.T) {
	longReason := "boom " + strings.Repeat("detail ", 80)
	longArg := strings.Repeat("argument ", 60)
	build := func(id string, vary bool) client.JobManifest {
		m := compareBaseManifest(id)
		m.Reason = longReason
		m.Transform.Cmd = []string{"sh", "-c", longArg}
		envNames := make([]string, 10)
		labels := make([]string, 10)
		for i := range envNames {
			envNames[i] = "ENV_SECRETISH_" + string(rune('A'+i))
			labels[i] = "LABEL_" + string(rune('A'+i))
		}
		if vary {
			envNames[len(envNames)-1] = "ENV_CHANGED_X"
			labels[len(labels)-1] = "LABEL_CHANGED_X"
		}
		m.Transform.EnvNames = envNames
		m.Worker.Labels = labels
		m.Attempts = make([]client.ManifestAttempt, 25)
		for i := range m.Attempts {
			m.Attempts[i] = client.ManifestAttempt{
				Number:   i + 1,
				JobID:    "exec-job",
				Started:  "2026-12-16T00:00:01Z",
				Finished: "2026-12-16T00:00:05Z",
				State:    "success",
			}
		}
		m.Attempts[0].Reason = longReason
		if vary {
			m.Attempts[24].State = "failure"
		}
		return m
	}
	_, srv := newCompareFakeServer(t, map[string]client.JobManifest{
		"j1": build("j1", false),
		"j2": build("j2", true),
	}, nil)

	out, errOut, code := runJobCompareCLI(t, srv, "compare", "--json", "j1", "j2")
	if code != 0 {
		t.Fatalf("job compare exit = %d, stderr=%q", code, errOut)
	}
	for _, forbidden := range []string{"ENV_SECRETISH_", "LABEL_", longReason, longArg} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("JSON output dumped large metadata %q:\n%s", forbidden, out)
		}
	}
	report, _ := decodeCompareReport(t, out)
	diffs := compareDiffMap(report)
	for _, field := range []string{"transform.envNames", "worker.labels", "attempts[24].state"} {
		if _, ok := diffs[field]; !ok {
			t.Fatalf("missing diff %q despite large-metadata change; got %+v", field, report.Differences)
		}
	}
	for _, field := range []string{"transform.envNames", "worker.labels"} {
		d := diffs[field]
		if !strings.Contains(d.A, "10 items (sha256:") || !strings.Contains(d.B, "10 items (sha256:") {
			t.Fatalf("diff %q not summarized: A=%q B=%q", field, d.A, d.B)
		}
		if strings.Contains(d.A, "ENV_") || strings.Contains(d.A, "LABEL_") || strings.Contains(d.B, "ENV_") || strings.Contains(d.B, "LABEL_") {
			t.Fatalf("diff %q leaked raw metadata: A=%q B=%q", field, d.A, d.B)
		}
	}
	side := report.A
	if side.AttemptCount != 25 || len(side.Attempts) != 20 || !side.AttemptsTruncated || side.AttemptsDigest == "" {
		t.Fatalf("attempt summary not bounded: count=%d shown=%d truncated=%t digest=%q",
			side.AttemptCount, len(side.Attempts), side.AttemptsTruncated, side.AttemptsDigest)
	}
	if !strings.Contains(side.Attempts[0].Reason, "chars, sha256:") || len(side.Attempts[0].Reason) >= len(longReason) {
		t.Fatalf("attempt reason not summarized: %q", side.Attempts[0].Reason)
	}
	if !strings.Contains(side.Reason, "chars, sha256:") || len(side.Reason) >= len(longReason) {
		t.Fatalf("job reason not summarized: %q", side.Reason)
	}
	if side.Transform.EnvNameCount != 10 || side.Transform.EnvNamesDigest == "" ||
		side.Transform.CmdCount != 3 || side.Transform.CmdDigest == "" ||
		side.Worker.LabelCount != 10 || side.Worker.LabelsDigest == "" {
		t.Fatalf("transform/worker summary incomplete: %+v %+v", side.Transform, side.Worker)
	}

	text, _, code := runJobCompareCLI(t, srv, "compare", "j1", "j2")
	if code != 0 {
		t.Fatalf("text compare exit = %d", code)
	}
	for _, forbidden := range []string{"ENV_SECRETISH_", "LABEL_", longReason, longArg} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("text output dumped large metadata %q:\n%s", forbidden, text)
		}
	}
	for _, want := range []string{
		"changed transform.envNames:",
		"changed worker.labels:",
		"changed attempts[24].state:",
		"attempts: 25 (showing 20)",
		"envNames=10",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text output missing %q:\n%s", want, text)
		}
	}
}

func TestJobCompareDatumOutputReferences(t *testing.T) {
	a := compareBaseManifest("j1")
	a.DatumResults = []client.ManifestDatumResult{{
		DatumID: "a.txt", Outcome: "success", InputHash: "in-a",
		InputFiles:   []client.ManifestDatumFile{{Path: "a.txt", Hash: "in-blob-a", Size: 3}},
		OutputFiles:  []client.ManifestDatumFile{{Path: "a.txt", Hash: "blob-a", Size: 5}},
		OutputCommit: "out1", Tries: 1,
		ExecutionIdentity: &client.ExecutionIdentity{PipelineVersion: 2, TransformHash: "th1"},
	}}
	b := compareBaseManifest("j2")
	b.DatumResults = []client.ManifestDatumResult{
		{
			DatumID: "a.txt", Outcome: "skipped", InputHash: "in-a",
			InputFiles:   []client.ManifestDatumFile{{Path: "a.txt", Hash: "in-blob-a", Size: 3}},
			OutputFiles:  []client.ManifestDatumFile{{Path: "a.txt", Hash: "blob-b", Size: 6}},
			OutputCommit: "out2", CarriedFromJob: "j1", CarriedFromOutputCommit: "out1",
			ExecutionIdentity: &client.ExecutionIdentity{PipelineVersion: 2, TransformHash: "th2"},
		},
		{
			DatumID: "b.txt", Outcome: "success", InputHash: "in-b",
			InputFiles:   []client.ManifestDatumFile{},
			OutputFiles:  []client.ManifestDatumFile{{Path: "b.txt", Hash: "blob-b2", Size: 7}},
			OutputCommit: "out2",
		},
	}
	_, srv := newCompareFakeServer(t, map[string]client.JobManifest{"j1": a, "j2": b}, nil)
	out, errOut, code := runJobCompareCLI(t, srv, "compare", "--json", "j1", "j2")
	if code != 0 || errOut != "" {
		t.Fatalf("job compare --json exit=%d stderr=%q", code, errOut)
	}
	report, _ := decodeCompareReport(t, out)
	if report.Identical {
		t.Fatal("datum output differences reported identical")
	}
	diffs := compareDiffMap(report)
	for _, field := range []string{
		"datumResults.count",
		"datumResults[0].outcome",
		"datumResults[0].outputFiles",
		"datumResults[0].outputCommit",
		"datumResults[0].carriedFromJob",
		"datumResults[0].executionIdentity",
		"datumResults[1].datumId",
		"datumResults[1].outputFiles",
	} {
		if _, ok := diffs[field]; !ok {
			t.Fatalf("missing datum diff %q; got %+v", field, report.Differences)
		}
	}
	if !strings.Contains(diffs["datumResults[0].outputFiles"].A, "blob-a") ||
		!strings.Contains(diffs["datumResults[0].outputFiles"].B, "blob-b") {
		t.Fatalf("output file diff not explicit: %+v", diffs["datumResults[0].outputFiles"])
	}
	if report.A.DatumResults[0].OutputFiles[0].Path != "a.txt" ||
		report.A.DatumResults[0].OutputFiles[0].Hash != "blob-a" ||
		report.A.DatumResults[0].OutputFiles[0].Size != 5 ||
		report.A.DatumResults[0].OutputCommit != "out1" {
		t.Fatalf("side A datum result refs = %+v", report.A.DatumResults)
	}
	if report.B.DatumResults[0].CarriedFromJob != "j1" || report.B.DatumResults[0].CarriedFromOutputCommit != "out1" {
		t.Fatalf("side B carried provenance = %+v", report.B.DatumResults[0])
	}
	text, _, code := runJobCompareCLI(t, srv, "compare", "j1", "j2")
	if code != 0 {
		t.Fatalf("text compare exit = %d", code)
	}
	for _, want := range []string{"datum results: 2", "a.txt outcome=success outputCommit=out1 outputs=1", "changed datumResults[0].outputCommit: out1 -> out2"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text output missing %q:\n%s", want, text)
		}
	}
}
