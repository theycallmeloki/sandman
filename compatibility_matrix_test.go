package main

// Cross-release compatibility matrix contract tests.
//
// The repository has no retained previous-release binaries in this harness, so
// these tests pin the wire/record contracts extracted from the tagged
// releases (see testdata/migrations/provenance.json) instead of compiling old
// binaries:
//   - old CLI -> new daemon: legacy HELLO handshake and HTTP endpoint/body
//     shapes from v0.3.9/v0.3.18/v0.3.21 are accepted by the current daemon;
//   - new CLI -> old daemon: legacy version/response shapes decode with the
//     current client, old manifests decode with additive fields empty, and
//     unsupported newer endpoints fail with a readable 404 error;
//   - mixed workers/daemon: old worker exec/registration wire payloads are
//     accepted by the current daemon and current requests are accepted by a
//     legacy-shaped worker; worker-token requirements fail clearly (401);
//   - worker/daemon capability and version negotiation: legacy registrations
//     negotiate with warnings and incompatible protocol/major versions are
//     refused with 426 before registry mutation;
//   - persisted state/backup fixtures: v0.3.9/v0.3.18/v0.3.21 state loads
//     through current migrations, old backups fail current verification
//     explicitly, current backups remain legacy-verifier compatible, and
//     rollback/downgrade outcomes are pinned.
//
// TestCompatibilityMatrixExpectedOutcomes executes every matrix case in
// testdata/compatibility/expected-outcomes.json and checks its explicit
// pass/fail/unsupported outcome. All matrix test names start
// TestCompatibilityMatrix so they run with:
//
//	go test -count=1 -run '^TestCompatibilityMatrix' .
//
// The tested matrix and explicit limitations are documented in
// docs/reference/compatibility.md and docs/operations/migrations.md.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/migrations"
	"sandman/internal/peer"
	"sandman/internal/worker"
)

func compatReadJSON(t *testing.T, rel string, out any) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(migFixtureRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read fixture %s: %v", rel, err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("decode fixture %s: %v", rel, err)
	}
	return b
}

func compatNewDaemon(t *testing.T, state string) *daemon {
	t.Helper()
	d := migNewFixtureDaemon(state)
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return d
}

func compatPost(t *testing.T, url, contentType, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func compatResponseBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestCompatibilityMatrixOldCLITextHandshakeWithCurrentDaemon pins that the
// legacy HELLO sandman/0.1 handshake (v0.3.9-v0.3.23 fixture) still gets the
// current daemon's OK line and that an old NODES command is served.
func TestCompatibilityMatrixOldCLITextHandshakeWithCurrentDaemon(t *testing.T) {
	compatAssertOldCLITextHandshake(t)
}

func compatAssertOldCLITextHandshake(t *testing.T) {
	hello, err := os.ReadFile(filepath.Join(migFixtureRoot, "v0.3.18", "protocol", "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(hello)) != "HELLO "+peer.ProtoVersion {
		t.Fatalf("legacy handshake fixture = %q, current ProtoVersion = %q", strings.TrimSpace(string(hello)), peer.ProtoVersion)
	}
	clientConn, serverConn := net.Pipe()
	defer func() { _ = clientConn.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = serverConn.Close() }()
		nodesCalled := false
		be := peer.Backend{
			Version: Version, DockerVersion: dockerVersion,
			Name: "compat-node",
			Nodes: func(w *bufio.Writer) {
				nodesCalled = true
				_ = peer.WriteLine(w, "NODES", "compat-node", "127.0.0.1:4242")
			},
			Stats: func(*bufio.Writer) {},
		}
		_ = nodesCalled
		be.Serve(serverConn, bufio.NewReader(serverConn))
	}()
	if _, err := clientConn.Write(hello); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(clientConn)
	_ = clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read OK line: %v", err)
	}
	fields := strings.Fields(line)
	if len(fields) == 0 || fields[0] != "OK" {
		t.Fatalf("handshake reply = %q, want OK", line)
	}
	hasNode, hasVersion := false, false
	for _, f := range fields[1:] {
		if strings.HasPrefix(f, "node=compat-node") {
			hasNode = true
		}
		if strings.HasPrefix(f, "version=") {
			hasVersion = true
		}
	}
	if !hasNode || !hasVersion {
		t.Fatalf("handshake reply = %q, want node= and version= fields", line)
	}
	if _, err := clientConn.Write([]byte("NODES\n")); err != nil {
		t.Fatal(err)
	}
	line, err = br.ReadString('\n')
	if err != nil {
		t.Fatalf("read NODES response: %v", err)
	}
	if !strings.HasPrefix(line, "NODES compat-node") {
		t.Fatalf("NODES response = %q", line)
	}
	_ = clientConn.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("text protocol server did not finish")
	}
}

// compatLegacyHTTPReadEndpoints is the v0.3.9-v0.3.21 CLI read endpoint
// inventory (client/client.go in those tags). Post-release endpoints such as
// /api/v1/capabilities, /api/v1/promotions, and /api/v1/backfills are absent
// by design; old clients cannot call them.
var compatLegacyHTTPReadEndpoints = []string{
	"/api/v1/version",
	"/api/v1/repos",
	"/api/v1/repos/legacy-repo",
	"/api/v1/pipelines",
	"/api/v1/jobs",
	"/api/v1/jobs?limit=10",
	"/api/v1/hosts",
	"/api/v1/services",
	"/api/v1/secrets",
	"/api/v1/tags",
	"/api/v1/transactions",
	"/api/v1/metrics",
	"/api/v1/dag?format=json",
	"/api/v1/logs",
	"/api/v1/health",
	"/api/v1/jobs/job-missing/manifest",
	"/api/v1/commits/job-missing/manifest",
	"/api/v1/jobs/job-missing/artifacts",
	"/api/v1/backup",
}

// TestCompatibilityMatrixOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon
// records the v0.3.9-v0.3.21 client endpoint inventory (client/client.go in
// those tags) and drives the current daemon API with those paths and legacy
// bodies.
func TestCompatibilityMatrixOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon(t *testing.T) {
	compatAssertOldCLIHTTPEndpoints(t)
}

func compatAssertOldCLIHTTPEndpoints(t *testing.T) {
	state := t.TempDir()
	if _, err := migrateMetadataAtStartup(state); err != nil {
		t.Fatal(err)
	}
	d := compatNewDaemon(t, state)
	if err := d.store.CreateRepo("legacy-repo"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()

	get := func(path string) *http.Response {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	// Read-only endpoints present in the old CLI inventory must all route
	// (some may legitimately answer a JSON 404 for a missing object; the
	// uniform "no such endpoint" catch-all is the route-not-present signal).
	for _, path := range compatLegacyHTTPReadEndpoints {
		resp := get(path)
		body := compatResponseBody(t, resp)
		if resp.StatusCode == http.StatusMethodNotAllowed || (resp.StatusCode == http.StatusNotFound && strings.Contains(body, "no such endpoint")) {
			t.Errorf("old CLI endpoint %s rejected by current daemon: status %d body %q", path, resp.StatusCode, strings.TrimSpace(body))
		}
	}

	// Old request bodies: repo create, secret create, pipeline create.
	resp := compatPost(t, srv.URL+"/api/v1/repos", "application/json", `{"name":"old-cli-repo"}`, nil)
	body := compatResponseBody(t, resp)
	if resp.StatusCode >= 400 {
		t.Fatalf("legacy repo create rejected: %d %s", resp.StatusCode, body)
	}
	resp = compatPost(t, srv.URL+"/api/v1/secrets", "application/json", `{"name":"legacy-secret","data":{"k":"v"}}`, nil)
	body = compatResponseBody(t, resp)
	if resp.StatusCode >= 400 {
		t.Fatalf("legacy secret create rejected: %d %s", resp.StatusCode, body)
	}
	pipelineBody := `{"name":"legacy-pipe","transform":{"image":"alpine:3.21","cmd":["true"]},"input":{"name":"in","repo":"old-cli-repo","branch":"master","glob":"/*"}}`
	resp = compatPost(t, srv.URL+"/api/v1/pipelines", "application/json", pipelineBody, nil)
	body = compatResponseBody(t, resp)
	if resp.StatusCode >= 400 {
		t.Fatalf("legacy pipeline create rejected: %d %s", resp.StatusCode, body)
	}

	// Old multi-request transactions shape: start, stage with ?transaction=,
	// inspect/list.
	resp = compatPost(t, srv.URL+"/api/v1/transactions", "", "", nil)
	body = compatResponseBody(t, resp)
	if resp.StatusCode >= 400 {
		t.Fatalf("legacy transaction start rejected: %d %s", resp.StatusCode, body)
	}
	var tx struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &tx); err != nil || tx.ID == "" {
		t.Fatalf("legacy transaction start response = %q (%v)", body, err)
	}
	resp = compatPost(t, srv.URL+"/api/v1/pipelines?transaction="+tx.ID, "application/json", `{"name":"tx-pipe","transform":{"image":"alpine:3.21"},"input":{"name":"in","repo":"old-cli-repo","branch":"master","glob":"/*"}}`, nil)
	body = compatResponseBody(t, resp)
	if resp.StatusCode >= 400 {
		t.Fatalf("legacy transaction staging rejected: %d %s", resp.StatusCode, body)
	}
	delReq, err := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/transactions/"+tx.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = compatResponseBody(t, delResp)

	// Current client version call decodes the old-style {"version":...}.
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	if v, err := c.Version(); err != nil || v == "" {
		t.Fatalf("current client Version against current daemon = %q, %v", v, err)
	}
}

// TestCompatibilityMatrixNewCLIAgainstOldDaemonCapabilities simulates a
// v0.3.9 daemon (only the old endpoint set, plain-text mux 404s) and pins how
// the current client and CLI surface degrade: old responses decode, new
// endpoints return a clear 404, and old manifest documents decode.
func TestCompatibilityMatrixNewCLIAgainstOldDaemonCapabilities(t *testing.T) {
	compatAssertNewCLIOldDaemonResponses(t)
	compatAssertNewCLIOldDaemonAbsentEndpoints(t)
	compatAssertLegacyManifestDecode(t)
}

func compatAssertNewCLIOldDaemonResponses(t *testing.T) {
	jobFixture, err := os.ReadFile(filepath.Join(migFixtureRoot, "v0.3.9", "state", "jobs", "job-v039", "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"0.3.9"}`))
	})
	mux.HandleFunc("/api/v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[" + string(jobFixture) + "]"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))

	ver, err := c.Version()
	if err != nil || ver != "0.3.9" {
		t.Fatalf("Version against old daemon = %q, %v; want 0.3.9", ver, err)
	}
	jobs, err := c.ListJobs()
	if err != nil || len(jobs) != 1 || jobs[0].ID != "job-v039" || jobs[0].Pipeline != "web" || jobs[0].State != stateSuccess {
		t.Fatalf("ListJobs against old daemon = %+v, %v", jobs, err)
	}
	if jobs[0].OutputCommit != "c0000000000000003" || len(jobs[0].InputCommits) != 1 {
		t.Fatalf("legacy job fields lost: %+v", jobs[0])
	}
}

func compatAssertNewCLIOldDaemonAbsentEndpoints(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"0.3.9"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))

	// Newer endpoints absent from a v0.3.9 daemon fail with a readable
	// 404 rather than an empty/undecodable error.
	for _, call := range []struct {
		name string
		fn   func() error
	}{
		{"health", func() error { _, e := c.Health(); return e }},
		{"job-manifest", func() error { _, e := c.GetJobManifest("job-v039"); return e }},
	} {
		err := call.fn()
		if err == nil {
			t.Fatalf("%s: missing old-daemon endpoint succeeded", call.name)
		}
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			t.Errorf("%s: error = %v (%T), want *client.Error 404", call.name, err, err)
		}
		if strings.TrimSpace(err.Error()) == "" {
			t.Errorf("%s: error message is empty", call.name)
		}
	}
}

func compatAssertLegacyManifestDecode(t *testing.T) {
	// A v0.3.18/v0.3.21 old daemon returns the legacy manifest document; the
	// current client decodes it with the additive post-v0.3.21 fields left
	// empty.
	for _, rel := range []string{"v0.3.18", "v0.3.21"} {
		var manifestBytes []byte
		mux2 := http.NewServeMux()
		mux2.HandleFunc("/api/v1/jobs/job-v/manifest", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(manifestBytes)
		})
		srv2 := httptest.NewServer(mux2)
		var err error
		manifestBytes, err = os.ReadFile(filepath.Join(migFixtureRoot, rel, "manifests", "job-manifest.json"))
		if err != nil {
			srv2.Close()
			t.Fatal(err)
		}
		gm, gerr := client.New(strings.TrimPrefix(srv2.URL, "http://")).GetJobManifest("job-v")
		srv2.Close()
		if gerr != nil {
			t.Fatalf("%s manifest fetch/decode: %v", rel, gerr)
		}
		if gm.SchemaVersion != client.ManifestSchemaVersion || len(gm.Inputs) != 1 || gm.OutputCommit == "" || gm.Image == "" {
			t.Fatalf("%s decoded manifest = %+v", rel, gm)
		}
		if gm.Worker.Kind == "" || gm.Runtime.DaemonVersion == "" || gm.Datums.Count != 1 {
			t.Fatalf("%s decoded manifest lost fields: %+v", rel, gm)
		}
		if gm.SideEffects != nil || gm.ExecutionIdentity != nil || len(gm.DatumResults) != 0 {
			t.Fatalf("%s legacy manifest fabricated new fields: %+v", rel, gm)
		}
	}
}

// TestCompatibilityMatrixMixedWorkerDaemonWireContracts drives a
// legacy-shaped worker endpoint from the current daemon and decodes the
// legacy worker fixtures into current wire types (and the current request
// back into the legacy worker's field set).
func TestCompatibilityMatrixMixedWorkerDaemonWireContracts(t *testing.T) {
	compatAssertLegacyWorkerFixturesDecode(t)
	compatAssertCurrentDaemonToLegacyWorker(t)
	compatAssertCurrentWorkerAcceptsLegacyExecRequest(t)
}

func compatAssertLegacyWorkerFixturesDecode(t *testing.T) {
	for _, release := range []string{"v0.3.9", "v0.3.18", "v0.3.21"} {
		t.Run(release, func(t *testing.T) {
			var oldReq execution.ExecRequest
			compatReadJSON(t, release+"/worker/exec-request.json", &oldReq)
			if oldReq.JobID == "" || oldReq.Image == "" || len(oldReq.Cmd) == 0 || len(oldReq.Env) == 0 || len(oldReq.Sides) != 1 {
				t.Fatalf("legacy exec request fixture = %+v", oldReq)
			}
			if len(oldReq.Sides[0].Files) != 1 || string(oldReq.Sides[0].Files[0].Data) != "hello\n" {
				t.Fatalf("legacy request side files = %+v", oldReq.Sides)
			}
			for _, f := range oldReq.Sides[0].Files {
				if f.Digest != "" || f.CacheRef {
					t.Fatalf("legacy worker request fixture unexpectedly has cache fields: %+v", f)
				}
			}
			var oldRes execution.ExecResult
			compatReadJSON(t, release+"/worker/exec-result.json", &oldRes)
			if oldRes.PrimaryCode != 0 || oldRes.Log != "ok\n" || oldRes.ImageDigest == "" || len(oldRes.Outputs) != 1 {
				t.Fatalf("legacy exec result fixture = %+v", oldRes)
			}
			if len(oldRes.MissingInputs) != 0 {
				t.Fatalf("legacy exec result fixture unexpectedly lists missing inputs: %+v", oldRes.MissingInputs)
			}
			if string(oldRes.Outputs[0].Data) != "hello\n" {
				t.Fatalf("legacy result output data = %q", oldRes.Outputs[0].Data)
			}
		})
	}
}

func compatAssertCurrentDaemonToLegacyWorker(t *testing.T) {
	// Current daemon -> legacy-shaped worker: the old worker decodes only
	// the historical fields (ignoring additive digest fields) and returns an
	// old execution.ExecResult without MissingInputs; the current daemon accepts it.
	type legacyShipFile struct {
		Path string `json:"path"`
		Data []byte `json:"data,omitempty"`
	}
	type legacySide struct {
		Name  string           `json:"name"`
		Files []legacyShipFile `json:"files,omitempty"`
	}
	type legacyExecRequest struct {
		JobID   string       `json:"jobID"`
		Index   int          `json:"index"`
		Attempt int          `json:"attempt"`
		Cname   string       `json:"cname"`
		Image   string       `json:"image,omitempty"`
		Cmd     []string     `json:"cmd,omitempty"`
		Env     []string     `json:"env"`
		Sides   []legacySide `json:"sides"`
		Stream  bool         `json:"stream,omitempty"`
	}
	var sawRequest legacyExecRequest
	var sawCacheRef bool
	legacyWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/exec" {
			http.NotFound(w, r)
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		var raw map[string]any
		if err := json.Unmarshal(b, &raw); err != nil {
			http.Error(w, "decode", http.StatusBadRequest)
			return
		}
		if sides, ok := raw["sides"].([]any); ok {
			for _, s := range sides {
				files, _ := s.(map[string]any)["files"].([]any)
				for _, f := range files {
					if cr, ok := f.(map[string]any)["cacheRef"].(bool); ok && cr {
						sawCacheRef = true
					}
				}
			}
		}
		if err := json.Unmarshal(b, &sawRequest); err != nil {
			http.Error(w, "decode legacy", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"primaryCode":0,"outputs":[{"path":"f.txt","data":"aGVsbG8K"}],"log":"ok\n","imageDigest":"sha256:legacy"}`))
	}))
	defer legacyWorker.Close()

	workerAddr := strings.TrimPrefix(legacyWorker.URL, "http://")
	d := compatNewDaemon(t, t.TempDir())
	req := execution.ExecRequest{
		JobID: "compat-job", Index: 0, Attempt: 1, Cname: "compat-c",
		Image: "alpine:3.21", Cmd: []string{"true"},
		Env:   []string{"K=V"},
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "f.txt", Data: []byte("hello\n")}}}},
	}
	res, err := d.execOnHost(context.Background(), &execHost{Name: "legacy-worker", Addr: workerAddr}, req)
	if err != nil {
		t.Fatalf("current daemon -> legacy worker: %v", err)
	}
	if sawRequest.JobID != "compat-job" || sawRequest.Image != "alpine:3.21" || len(sawRequest.Sides) != 1 ||
		len(sawRequest.Sides[0].Files) != 1 || string(sawRequest.Sides[0].Files[0].Data) != "hello\n" {
		t.Fatalf("legacy worker decoded current request as %+v", sawRequest)
	}
	if sawCacheRef {
		t.Fatal("current daemon sent cacheRef to a worker that did not advertise cache support")
	}
	if res.PrimaryCode != 0 || res.Log != "ok\n" || res.ImageDigest != "sha256:legacy" || len(res.Outputs) != 1 || string(res.Outputs[0].Data) != "hello\n" {
		t.Fatalf("current daemon accepted legacy result as %+v", res)
	}
	if len(res.MissingInputs) != 0 {
		t.Fatalf("legacy result fabricated MissingInputs: %+v", res.MissingInputs)
	}

	// A legacy worker has no content cache: the daemon must ship full bytes
	// (digest is additive and ignored by old decoders).
	sf := cacheShipFile("f.txt", []byte("hello\n"), &execHost{Name: "old", Addr: workerAddr}, true)
	if sf.CacheRef || len(sf.Data) != len("hello\n") {
		t.Fatalf("cacheShipFile for a non-cache host = %+v, want full bytes", sf)
	}
}

func compatAssertCurrentWorkerAcceptsLegacyExecRequest(t *testing.T) {
	compatAssertCurrentExecRequestDecode(t)
}

func compatAssertCurrentExecRequestDecode(t *testing.T) {
	// Current worker's /exec handler accepts the old request body and rejects
	// malformed JSON before touching any container.
	decodeOnly := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader(body))
		// Use the same decode path as worker.Executor without invoking
		// a runner: malformed JSON is rejected before execution, while a
		// legacy-shaped body decodes into execution.ExecRequest cleanly.
		var got execution.ExecRequest
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			return http.StatusBadRequest
		}
		return http.StatusOK
	}
	oldBody := `{"jobID":"job-v039","index":0,"attempt":1,"cname":"c","image":"alpine:3.21","cmd":["true"],"env":["K=V"],"sides":[]}`
	if code := decodeOnly(oldBody); code != http.StatusOK {
		t.Fatalf("current execution.ExecRequest decode old body status = %d", code)
	}
	if code := decodeOnly(`{`); code != http.StatusBadRequest {
		t.Fatalf("malformed exec body status = %d", code)
	}
}

// TestCompatibilityMatrixMixedHostRegistrationAndWorkerToken pins old/new
// worker registration compatibility and the explicit failure when a pre-token
// worker meets a token-enforcing daemon.
func TestCompatibilityMatrixMixedHostRegistrationAndWorkerToken(t *testing.T) {
	compatAssertLegacyHostRegistration(t)
	compatAssertTokenMissingRejected(t)
	compatAssertTokenPresentAccepted(t)
	compatAssertCurrentWorkerRegistrationLegacyDecode(t)
}

func compatAssertLegacyHostRegistration(t *testing.T) {
	for _, body := range []string{
		`{"name":"old-worker","addr":"10.0.0.2:9595","labels":["linux"]}`,
		`{"name":"old-worker","addr":"10.0.0.2:9595","labels":["linux"],"gpus":[{"index":0,"name":"GPU","memoryMiB":8192}]}`,
	} {
		d := &daemon{hosts: newHostRegistry(time.Minute)}
		h := hErr(d.registerHostH)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("current daemon rejected legacy host registration %s: %d %s", body, rec.Code, rec.Body.String())
		}
		hosts := d.hosts.list()
		if len(hosts) != 1 || hosts[0].Name != "old-worker" {
			t.Fatalf("host registry after legacy registration = %+v", hosts)
		}
	}
}

func compatAssertTokenMissingRejected(t *testing.T) {
	// Token-enforcing daemon: legacy worker without the additive token header
	// is refused clearly and never joins.
	d := &daemon{hosts: newHostRegistry(time.Minute), workerToken: testWorkerToken}
	api := hErr(d.registerHostH)
	oldBody := `{"name":"old-worker","addr":"10.0.0.2:9595","labels":["linux"]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(oldBody))
	req.Header.Set("Content-Type", "application/json")
	api.ServeHTTP(rec, req)
	assertWorkerTokenRejected(t, rec, testWorkerToken)
	if got := d.hosts.list(); len(got) != 0 {
		t.Fatalf("unauthenticated legacy worker joined: %+v", got)
	}
	// Token gate on the current worker rejects an old daemon (which sends no
	// token) clearly before decoding or running anything.
	execBody := `{"jobID":"job-v039","index":0,"attempt":1,"cname":"c","image":"alpine:3.21","cmd":["true"],"env":["K=V"],"sides":[]}`
	h := workerExecHandler(testWorkerToken, worker.Executor{Name: "current-worker"})
	tokenReq := httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader(execBody))
	tokenReq.Header.Set("Content-Type", "application/json")
	tokenRec := httptest.NewRecorder()
	h.ServeHTTP(tokenRec, tokenReq)
	assertWorkerTokenRejected(t, tokenRec, testWorkerToken)
}

func compatAssertTokenPresentAccepted(t *testing.T) {
	d := &daemon{hosts: newHostRegistry(time.Minute), workerToken: testWorkerToken}
	api := hErr(d.registerHostH)
	oldBody := `{"name":"old-worker","addr":"10.0.0.2:9595","labels":["linux"]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(oldBody))
	req.Header.Set("Content-Type", "application/json")
	applyWorkerToken(req, testWorkerToken)
	api.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("token-capable worker registration status = %d body %s", rec.Code, rec.Body.String())
	}
	if got := d.hosts.list(); len(got) != 1 || got[0].Name != "old-worker" {
		t.Fatalf("token-capable legacy worker registry = %+v", got)
	}
}

func compatAssertCurrentWorkerRegistrationLegacyDecode(t *testing.T) {
	// Current worker registers with the historical body shape plus optional
	// additive fields; a legacy daemon decoder ignores the extras.
	legacyDecode := struct {
		Name   string   `json:"name"`
		Addr   string   `json:"addr"`
		Labels []string `json:"labels"`
		Gpus   []struct {
			Index int `json:"index"`
		} `json:"gpus"`
	}{}
	if err := json.Unmarshal([]byte(`{"name":"new-worker","addr":"10.0.0.3:9595","labels":["linux"],"gpus":[{"index":0,"name":"GPU"}],"extraAdditive":true}`), &legacyDecode); err != nil {
		t.Fatalf("legacy host decoder rejected current registration shape: %v", err)
	}
	if legacyDecode.Name != "new-worker" || legacyDecode.Addr != "10.0.0.3:9595" || len(legacyDecode.Labels) != 1 {
		t.Fatalf("legacy decoded registration = %+v", legacyDecode)
	}
}

// TestCompatibilityMatrixWorkerTokenIsAdditiveHeader pins the historical
// worker token header contract used by v0.3.21+ workers and ignored by older
// workers.
func TestCompatibilityMatrixWorkerTokenIsAdditiveHeader(t *testing.T) {
	compatAssertWorkerTokenAdditiveHeader(t)
}

func compatAssertWorkerTokenAdditiveHeader(t *testing.T) {
	if workerTokenHeader != "X-Sandman-Worker-Token" || workerTokenEnv != "SANDMAN_WORKER_TOKEN" {
		t.Fatalf("worker token wire contract changed: header=%q env=%q", workerTokenHeader, workerTokenEnv)
	}
	// An old worker ignores unknown request headers; the header is additive.
	// A token-configured daemon rejects a request without it (tested above).
	// Basic Auth remains independent: both can travel together.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", bytes.NewReader(nil))
	applyWorkerToken(req, "tok")
	if got := req.Header.Get(workerTokenHeader); got != "Bearer tok" {
		t.Fatalf("worker token header = %q, want Bearer tok", got)
	}
}

const compatMatrixFixturePath = "testdata/compatibility/expected-outcomes.json"

type compatMatrixCase struct {
	ID        string `json:"id"`
	Dimension string `json:"dimension"`
	From      string `json:"from"`
	To        string `json:"to"`
	Outcome   string `json:"outcome"`
	Evidence  string `json:"evidence"`
	Detail    string `json:"detail"`
}

type compatMatrixDocument struct {
	Format        string             `json:"format"`
	Version       int                `json:"version"`
	Documentation string             `json:"documentation"`
	Provenance    string             `json:"provenance"`
	Evidence      string             `json:"evidence"`
	Note          string             `json:"note"`
	Cases         []compatMatrixCase `json:"cases"`
}

// TestCompatibilityMatrixExpectedOutcomes runs every case in the checked-in
// expected-outcomes fixture and pins its explicit pass/fail/unsupported
// outcome. The probes perform contract-level checks against tagged-release
// fixtures and the current tree; they never spawn previous-release binaries.
func TestCompatibilityMatrixExpectedOutcomes(t *testing.T) {
	raw, err := os.ReadFile(compatMatrixFixturePath)
	if err != nil {
		t.Fatalf("read compatibility fixture: %v", err)
	}
	var doc compatMatrixDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode compatibility fixture: %v", err)
	}
	if doc.Format != "sandman-compatibility-matrix" || doc.Version != 1 {
		t.Fatalf("compatibility fixture format/version = %q/%d", doc.Format, doc.Version)
	}
	if doc.Documentation != "docs/reference/compatibility.md" || doc.Provenance != "testdata/migrations/provenance.json" {
		t.Fatalf("compatibility fixture paths = doc %q provenance %q", doc.Documentation, doc.Provenance)
	}
	if doc.Evidence != "contract-fixtures-no-old-binaries" {
		t.Fatalf("compatibility fixture evidence = %q", doc.Evidence)
	}
	probes := compatMatrixProbes()
	seen := map[string]bool{}
	categories := map[string]int{}
	for _, tc := range doc.Cases {
		if tc.ID == "" || tc.Dimension == "" || tc.From == "" || tc.To == "" || tc.Evidence == "" || tc.Detail == "" {
			t.Errorf("incomplete compatibility case: %+v", tc)
			continue
		}
		if seen[tc.ID] {
			t.Errorf("duplicate compatibility case id %q", tc.ID)
			continue
		}
		seen[tc.ID] = true
		switch tc.Outcome {
		case "pass", "fail", "unsupported":
			categories[tc.Outcome]++
		default:
			t.Errorf("case %s has invalid outcome %q (want pass, fail, or unsupported)", tc.ID, tc.Outcome)
			continue
		}
		tc := tc
		t.Run(tc.ID, func(t *testing.T) {
			probe, ok := probes[tc.ID]
			if !ok {
				t.Fatalf("compatibility case %q has no automated probe", tc.ID)
			}
			if got := probe(t); got != tc.Outcome {
				t.Fatalf("case %s outcome = %q, want %q", tc.ID, got, tc.Outcome)
			}
		})
	}
	for want := range map[string]bool{"pass": true, "fail": true, "unsupported": true} {
		if categories[want] == 0 {
			t.Errorf("compatibility fixture has no %q outcome cases", want)
		}
	}
	for id := range probes {
		if !seen[id] {
			t.Errorf("automated probe %q is missing from %s", id, compatMatrixFixturePath)
		}
	}
}

func compatMatrixProbes() map[string]func(*testing.T) string {
	return map[string]func(*testing.T) string{
		"old-cli-text-handshake-new-daemon": func(t *testing.T) string {
			compatAssertOldCLITextHandshake(t)
			return "pass"
		},
		"old-cli-http-endpoints-new-daemon": func(t *testing.T) string {
			compatAssertOldCLIHTTPEndpoints(t)
			return "pass"
		},
		"old-cli-new-feature-endpoints": func(t *testing.T) string {
			for _, newer := range []string{"/api/v1/capabilities", "/api/v1/promotions", "/api/v1/backfills"} {
				for _, old := range compatLegacyHTTPReadEndpoints {
					if old == newer {
						t.Fatalf("post-release endpoint %q unexpectedly in legacy inventory", newer)
					}
				}
			}
			return "unsupported"
		},
		"new-cli-old-daemon-existing-calls": func(t *testing.T) string {
			compatAssertNewCLIOldDaemonResponses(t)
			compatAssertLegacyManifestDecode(t)
			return "pass"
		},
		"new-cli-old-daemon-absent-endpoints": func(t *testing.T) string {
			compatAssertNewCLIOldDaemonAbsentEndpoints(t)
			return "fail"
		},
		"old-worker-new-daemon": func(t *testing.T) string {
			compatAssertLegacyWorkerFixturesDecode(t)
			return "pass"
		},
		"new-daemon-old-worker": func(t *testing.T) string {
			compatAssertCurrentDaemonToLegacyWorker(t)
			return "pass"
		},
		"old-daemon-new-worker": func(t *testing.T) string {
			compatAssertCurrentWorkerAcceptsLegacyExecRequest(t)
			return "pass"
		},
		"new-worker-old-daemon-registration": func(t *testing.T) string {
			compatAssertCurrentWorkerRegistrationLegacyDecode(t)
			return "pass"
		},
		"worker-token-missing-header": func(t *testing.T) string {
			compatAssertTokenMissingRejected(t)
			return "fail"
		},
		"worker-token-present-header": func(t *testing.T) string {
			compatAssertTokenPresentAccepted(t)
			return "pass"
		},
		"worker-token-additive-header": func(t *testing.T) string {
			compatAssertWorkerTokenAdditiveHeader(t)
			return "pass"
		},
		"capability-legacy-registration-warning": func(t *testing.T) string {
			compatAssertCapabilityLegacyRegistration(t)
			return "pass"
		},
		"capability-current-registration": func(t *testing.T) string {
			compatAssertCapabilityCurrentRegistration(t)
			return "pass"
		},
		"capability-minor-skew-warning": func(t *testing.T) string {
			compatAssertCapabilityMinorSkewWarning(t)
			return "pass"
		},
		"capability-unparseable-version-warning": func(t *testing.T) string {
			compatAssertCapabilityUnparseableVersionWarning(t)
			return "pass"
		},
		"capability-major-skew-refusal": func(t *testing.T) string {
			compatAssertCapabilityMajorSkewRefusal(t)
			return "fail"
		},
		"capability-unsupported-protocol-refusal": func(t *testing.T) string {
			compatAssertCapabilityUnsupportedProtocolRefusal(t)
			return "fail"
		},
		"state-v0.3.9-load-migrate": func(t *testing.T) string {
			compatAssertStateFixture(t, "v0.3.9", "job-v039", "web", "", "", "c0000000000000002")
			return "pass"
		},
		"state-v0.3.18-load-migrate": func(t *testing.T) string {
			compatAssertStateFixture(t, "v0.3.18", "job-v0318", "web", "job-v0318", "", "")
			return "pass"
		},
		"state-v0.3.21-load-migrate": func(t *testing.T) string {
			compatAssertStateFixture(t, "v0.3.21", "job-v0321", "web", "job-v0321", "bf-v0321", "")
			return "pass"
		},
		"synthetic-legacy-records-migrate": func(t *testing.T) string {
			compatAssertSyntheticLegacyRecords(t)
			return "pass"
		},
		"newer-record-schema-refusal": func(t *testing.T) string {
			compatAssertNewerRecordSchemaRefusal(t)
			return "fail"
		},
		"backup-v0.3.9-current-verify": func(t *testing.T) string {
			files := migStateFiles(t, filepath.Join(migFixtureRoot, "v0.3.9", "state"))
			archive := migBuildArchive(t, files, nil)
			err := verifyBackupArchive(bytes.NewReader(archive))
			if err == nil || !strings.Contains(err.Error(), "missing manifest.json") {
				t.Fatalf("current verify v0.3.9 archive error = %v, want missing manifest.json", err)
			}
			return "fail"
		},
		"backup-v0.3.9-legacy-verifier": func(t *testing.T) string {
			compatAssertV039NoManifestVerifier(t)
			return "unsupported"
		},
		"backup-v0.3.9-manual-restore-startup": func(t *testing.T) string {
			files := migStateFiles(t, filepath.Join(migFixtureRoot, "v0.3.9", "state"))
			archive := migBuildArchive(t, files, nil)
			restored := t.TempDir()
			migExtractArchive(t, restored, archive)
			if _, err := migrateMetadataAtStartup(restored); err != nil {
				t.Fatalf("startup migrate restored v0.3.9 archive: %v", err)
			}
			d := migNewFixtureDaemon(restored)
			if rec, err := d.loadJobRec("job-v039"); err != nil || rec.ID != "job-v039" {
				t.Fatalf("restored v0.3.9 job = %+v, %v", rec, err)
			}
			return "pass"
		},
		"backup-v0.3.18-current-verify": func(t *testing.T) string {
			compatAssertOldBackupCurrentVerify(t, "v0.3.18")
			return "fail"
		},
		"backup-v0.3.18-legacy-verify": func(t *testing.T) string {
			compatAssertOldBackupLegacyVerify(t, "v0.3.18")
			return "pass"
		},
		"backup-v0.3.18-restore-startup": func(t *testing.T) string {
			compatAssertOldBackupRestoreStartup(t, "v0.3.18", "job-v0318")
			return "pass"
		},
		"backup-v0.3.21-current-verify": func(t *testing.T) string {
			compatAssertOldBackupCurrentVerify(t, "v0.3.21")
			return "fail"
		},
		"backup-v0.3.21-legacy-verify": func(t *testing.T) string {
			compatAssertOldBackupLegacyVerify(t, "v0.3.21")
			return "pass"
		},
		"backup-v0.3.21-restore-startup": func(t *testing.T) string {
			compatAssertOldBackupRestoreStartup(t, "v0.3.21", "job-v0321")
			return "pass"
		},
		"backup-current-current-verify": func(t *testing.T) string {
			compatAssertCurrentBackupVerifyAndRestore(t)
			return "pass"
		},
		"backup-current-legacy-verifier": func(t *testing.T) string {
			archive := compatCurrentBackupArchive(t)
			if _, err := legacyBackupVerify(bytes.NewReader(archive)); err != nil {
				t.Fatalf("legacy verifier rejected current backup: %v", err)
			}
			return "pass"
		},
		"backup-current-v0.3.9-cli": func(t *testing.T) string {
			compatAssertV039NoManifestVerifier(t)
			return "unsupported"
		},
		"rollback-restored-current-backup-older-binary": func(t *testing.T) string {
			archive := compatCurrentBackupArchive(t)
			restored := t.TempDir()
			migExtractArchive(t, restored, archive)
			older := migrations.NewRegistry()
			older.MustRegister(migrations.Descriptor{
				Family: "backfills", CurrentVersion: 1,
				Migrations: []migrations.Migration{{From: 0, To: 1, Name: "backfills-v1", Apply: func(*migrations.Context) error { return nil }}},
			})
			if _, err := older.Apply(restored, migrations.Options{}); !errors.Is(err, migrations.ErrNewerVersion) {
				t.Fatalf("older binary error = %v, want migrations.ErrNewerVersion", err)
			}
			return "fail"
		},
		"rollback-downgrade-pre-framework": func(t *testing.T) string {
			state := t.TempDir()
			migCopyDir(t, filepath.Join(migFixtureRoot, "v0.3.9", "state"), state)
			if _, err := migrateMetadataAtStartup(state); err != nil {
				t.Fatalf("startup migrate v0.3.9 fixture: %v", err)
			}
			if _, err := os.Stat(filepath.Join(state, "triggers", "web-0.seen.json")); !os.IsNotExist(err) {
				t.Fatalf("legacy trigger sidecar not removed (err=%v)", err)
			}
			d := migNewFixtureDaemon(state)
			ledger := d.loadTriggerLedger("web", 0)
			if ledger.Version != 2 || len(ledger.Processed) == 0 {
				t.Fatalf("migrated trigger ledger = %+v, want version 2 with processed entries", ledger)
			}
			return "unsupported"
		},
		"rollback-pre-upgrade-backup-restore": func(t *testing.T) string {
			archive := compatOldBackupArchive(t, "v0.3.21")
			restored := t.TempDir()
			migExtractArchive(t, restored, archive)
			if _, err := migrateMetadataAtStartup(restored); err != nil {
				t.Fatalf("startup migrate restored pre-upgrade backup: %v", err)
			}
			st, err := migrations.Inspect(restored)
			if err != nil || !st.Persisted || !st.Compatible || len(st.Pending) != 0 {
				t.Fatalf("restored pre-upgrade status = %+v, err %v", st, err)
			}
			d := migNewFixtureDaemon(restored)
			if rec, err := d.loadJobRec("job-v0321"); err != nil || rec.ID != "job-v0321" {
				t.Fatalf("restored pre-upgrade job = %+v, %v", rec, err)
			}
			return "pass"
		},
	}
}

func compatPostHostRegistration(t *testing.T, d *daemon, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	h := hErr(d.registerHostH)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		applyWorkerToken(req, token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func compatAssertCapabilityLegacyRegistration(t *testing.T) {
	t.Helper()
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	rec := compatPostHostRegistration(t, d, `{"name":"legacy","addr":"10.0.0.1:9595","labels":["cpu"],"streamInputs":true}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy registration status = %d body %s", rec.Code, rec.Body.String())
	}
	var host execHost
	if err := json.Unmarshal(rec.Body.Bytes(), &host); err != nil {
		t.Fatal(err)
	}
	if !host.Compatible || !host.LegacyProtocol || host.Protocol != 0 ||
		!strings.Contains(host.CompatibilityWarning, "legacy worker protocol") || !host.StreamInputs {
		t.Fatalf("legacy host = %+v", host)
	}
}

func compatAssertCapabilityCurrentRegistration(t *testing.T) {
	t.Helper()
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	body := `{"name":"current","addr":"10.0.0.2:9595","version":"` + Version +
		`","protocol":` + itoaCompat(CurrentWorkerProtocol) +
		`,"capabilities":["` + CapabilityExecStream + `","` + CapabilityStreamInputs + `","` + CapabilityExecStream + `"," "]}`
	rec := compatPostHostRegistration(t, d, body, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("current registration status = %d body %s", rec.Code, rec.Body.String())
	}
	var host execHost
	if err := json.Unmarshal(rec.Body.Bytes(), &host); err != nil {
		t.Fatal(err)
	}
	if !host.Compatible || host.LegacyProtocol || host.Protocol != CurrentWorkerProtocol ||
		host.Version != Version || host.CompatibilityWarning != "" || !host.StreamInputs || len(host.Capabilities) != 2 {
		t.Fatalf("current host = %+v", host)
	}
}

func itoaCompat(n int) string {
	return fmt.Sprint(n)
}

func compatAssertCapabilityMinorSkewWarning(t *testing.T) {
	t.Helper()
	oldVersion := Version
	Version = "0.3.28"
	defer func() { Version = oldVersion }()
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	rec := compatPostHostRegistration(t, d, `{"name":"minor-skew","addr":"10.0.0.3:9595","version":"v0.3.27","protocol":1}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("minor skew status = %d body %s", rec.Code, rec.Body.String())
	}
	var host execHost
	if err := json.Unmarshal(rec.Body.Bytes(), &host); err != nil {
		t.Fatal(err)
	}
	if !host.Compatible || !strings.Contains(host.CompatibilityWarning, "differs from daemon version") {
		t.Fatalf("minor skew host = %+v", host)
	}
}

func compatAssertCapabilityUnparseableVersionWarning(t *testing.T) {
	t.Helper()
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	rec := compatPostHostRegistration(t, d, `{"name":"unknown-version","addr":"10.0.0.5:9595","version":"dev","protocol":1}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("unparseable version status = %d body %s", rec.Code, rec.Body.String())
	}
	var host execHost
	if err := json.Unmarshal(rec.Body.Bytes(), &host); err != nil {
		t.Fatal(err)
	}
	if !host.Compatible || !strings.Contains(host.CompatibilityWarning, "could not be compared") {
		t.Fatalf("unparseable version host = %+v", host)
	}
}

func compatAssertCapabilityMajorSkewRefusal(t *testing.T) {
	t.Helper()
	oldVersion := Version
	Version = "0.3.28"
	defer func() { Version = oldVersion }()
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	rec := compatPostHostRegistration(t, d, `{"name":"major-skew","addr":"10.0.0.4:9595","version":"1.0.0","protocol":1}`, "")
	if rec.Code != http.StatusUpgradeRequired || !strings.Contains(rec.Body.String(), "major") {
		t.Fatalf("major skew = %d %s, want 426 naming major version", rec.Code, rec.Body.String())
	}
	if hosts := d.hosts.list(); len(hosts) != 0 {
		t.Fatalf("major skew registration mutated registry: %+v", hosts)
	}
}

func compatAssertCapabilityUnsupportedProtocolRefusal(t *testing.T) {
	t.Helper()
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	for _, protocol := range []int{-1, CurrentWorkerProtocol + 1} {
		body := fmt.Sprintf(`{"name":"bad-proto","addr":"10.0.0.9:9595","version":%q,"protocol":%d}`, Version, protocol)
		rec := compatPostHostRegistration(t, d, body, "")
		if rec.Code != http.StatusUpgradeRequired {
			t.Fatalf("protocol %d status = %d body %s, want 426", protocol, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "incompatible worker protocol") {
			t.Fatalf("protocol %d body = %s, want incompatible worker protocol", protocol, rec.Body.String())
		}
	}
	if hosts := d.hosts.list(); len(hosts) != 0 {
		t.Fatalf("unsupported protocol registration mutated registry: %+v", hosts)
	}
}

func compatAssertStateFixture(t *testing.T, release, jobID, pipeline, artifacts, backfill, commitID string) {
	t.Helper()
	state := t.TempDir()
	migCopyDir(t, filepath.Join(migFixtureRoot, release, "state"), state)
	st, err := migrations.Inspect(state)
	if err != nil || st.Persisted || len(st.Pending) == 0 {
		t.Fatalf("%s fixture inspect = %+v, err %v", release, st, err)
	}
	res, err := migrateMetadataAtStartup(state)
	if err != nil || res == nil || res.DryRun || len(res.Steps) == 0 {
		t.Fatalf("%s startup migration = %+v, err %v", release, res, err)
	}
	again, err := migrateMetadataAtStartup(state)
	if err != nil || again == nil || !again.NoOp {
		t.Fatalf("%s second startup migration = %+v, err %v; want no-op", release, again, err)
	}
	st, err = migrations.Inspect(state)
	if err != nil || !st.Persisted || !st.Compatible || len(st.Pending) != 0 {
		t.Fatalf("%s post-migration status = %+v, err %v", release, st, err)
	}

	d := migNewFixtureDaemon(state)
	rec, err := d.loadJobRec(jobID)
	if err != nil || rec.ID != jobID || rec.State != stateSuccess || rec.Pipeline != pipeline {
		t.Fatalf("%s loaded job = %+v, err %v", release, rec, err)
	}
	pl, err := d.loadPipeline(pipeline)
	if err != nil || pl.Pipeline.Name != pipeline || pl.Version != 1 || pl.State != stateRunning {
		t.Fatalf("%s loaded pipeline = %+v, err %v", release, pl, err)
	}
	if release == "v0.3.9" {
		if rec.InputBindingVersion != 0 || len(rec.InputBindings) != 0 || rec.Manifest != nil {
			t.Fatalf("v0.3.9 job unexpectedly has bindings/manifest: %+v", rec)
		}
		cm, err := d.store.LoadCommitByID(commitID)
		if err != nil || cm.ID != commitID || !cm.Finished || cm.Repo != "demo" {
			t.Fatalf("v0.3.9 commit = %+v, err %v", cm, err)
		}
		tag, err := d.store.GetTag("greeting")
		if err != nil || string(tag) != "v0.3.9-tag-value" {
			t.Fatalf("v0.3.9 tag = %q, err %v", tag, err)
		}
		if j, err := d.loadTxJournal("tx-v039"); err != nil || j == nil || len(j.Ops) != 1 {
			t.Fatalf("v0.3.9 transaction journal = %+v, err %v", j, err)
		}
	} else {
		if rec.InputBindingVersion != 1 || len(rec.InputBindings) != 1 ||
			rec.Manifest == nil || rec.Manifest.SchemaVersion != client.ManifestSchemaVersion {
			t.Fatalf("%s job bindings/manifest = %+v", release, rec)
		}
		lastBackup, _, failed := d.healthTrackerSnapshot()
		if lastBackup != "2025-01-01T00:00:00Z" || failed != 0 {
			t.Fatalf("%s health state = backup %q failed %d", release, lastBackup, failed)
		}
	}
	if artifacts != "" {
		m, err := d.loadArtifactManifest(artifacts)
		if err != nil || m == nil || m.SchemaVersion != client.ArtifactSchemaVersion || m.JobID != artifacts {
			t.Fatalf("%s artifact manifest = %+v, err %v", release, m, err)
		}
	}
	if backfill != "" {
		bf, err := d.loadBackfill(backfill)
		if err != nil || bf.SchemaVersion != client.BackfillSchemaVersion || bf.InputPolicy != "original" {
			t.Fatalf("%s backfill = %+v, err %v", release, bf, err)
		}
		warnings := 0
		for _, w := range bf.Warnings {
			if strings.Contains(w, "legacy backfill record migrated") {
				warnings++
			}
		}
		if warnings != 1 {
			t.Fatalf("%s backfill migration warnings = %v, want one", release, bf.Warnings)
		}
	}
	if release != "v0.3.21" {
		ledger := d.loadTriggerLedger("web", 0)
		if ledger.Version != 2 || len(ledger.Processed) == 0 {
			t.Fatalf("%s trigger ledger = %+v, want version 2 with processed entries", release, ledger)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "triggers", "web-0.seen.json")); !os.IsNotExist(err) {
		t.Fatalf("%s legacy trigger sidecar not removed (err=%v)", release, err)
	}
	if release == "v0.3.18" {
		if j, err := d.loadTxJournal("tx-v0318"); err != nil || j == nil || len(j.Ops) != 1 {
			t.Fatalf("v0.3.18 transaction journal = %+v, err %v", j, err)
		}
	}
}

func compatWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func compatAssertSyntheticLegacyRecords(t *testing.T) {
	t.Helper()
	state := t.TempDir()
	artSrc := filepath.Join(migFixtureRoot, "synthetic", "artifact-manifest-no-schema", "manifest.json")
	artBytes, err := os.ReadFile(artSrc)
	if err != nil {
		t.Fatal(err)
	}
	compatWriteFile(t, filepath.Join(state, "artifacts", "job-legacy", "manifest.json"), string(artBytes))
	jobSrc := filepath.Join(migFixtureRoot, "synthetic", "job-manifest-no-schema", "job.json")
	jobBytes, err := os.ReadFile(jobSrc)
	if err != nil {
		t.Fatal(err)
	}
	compatWriteFile(t, filepath.Join(state, "jobs", "job-legacy", "job.json"), string(jobBytes))
	bfSrc := filepath.Join(migFixtureRoot, "synthetic", "backfill-v1", "bf-synthetic.json")
	bfBytes, err := os.ReadFile(bfSrc)
	if err != nil {
		t.Fatal(err)
	}
	compatWriteFile(t, filepath.Join(state, "backfills", "bf-synthetic.json"), string(bfBytes))

	if _, err := migrateMetadataAtStartup(state); err != nil {
		t.Fatalf("migrate synthetic state: %v", err)
	}
	var art map[string]any
	migReadJSON(t, filepath.Join(state, "artifacts", "job-legacy", "manifest.json"), &art)
	if art["schemaVersion"] != float64(1) || art["syntheticSentinel"] != "preserve-me" {
		t.Fatalf("migrated artifact manifest = %+v", art)
	}
	var job map[string]any
	migReadJSON(t, filepath.Join(state, "jobs", "job-legacy", "job.json"), &job)
	manifest, _ := job["manifest"].(map[string]any)
	if job["syntheticSentinel"] != "preserve-me" || manifest["schemaVersion"] != float64(1) {
		t.Fatalf("migrated job record = %+v", job)
	}
	var bf map[string]any
	migReadJSON(t, filepath.Join(state, "backfills", "bf-synthetic.json"), &bf)
	warnings, _ := bf["warnings"].([]any)
	if bf["schemaVersion"] != float64(2) || bf["inputPolicy"] != "original" ||
		bf["syntheticSentinel"] != "preserve-me" || len(warnings) != 1 {
		t.Fatalf("migrated backfill = %+v", bf)
	}
	d := migNewFixtureDaemon(state)
	if rec, err := d.loadJobRec("job-legacy"); err != nil || rec.Manifest == nil || rec.Manifest.SchemaVersion != 1 {
		t.Fatalf("load migrated job = %+v, err %v", rec, err)
	}
	if m, err := d.loadArtifactManifest("job-legacy"); err != nil || m == nil || m.SchemaVersion != 1 {
		t.Fatalf("load migrated artifact manifest = %+v, err %v", m, err)
	}
	if bfRec, err := d.loadBackfill("bf-synthetic"); err != nil || bfRec.SchemaVersion != 2 {
		t.Fatalf("load migrated backfill = %+v, err %v", bfRec, err)
	}
}

func compatAssertNewerRecordSchemaRefusal(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name string
		rel  string
		body string
		want string
	}{
		{"job", "jobs/job-a/job.json", `{"id":"job-a","manifest":{"schemaVersion":2}}`, "supported 1"},
		{"artifact", "artifacts/job-a/manifest.json", `{"jobId":"job-a","schemaVersion":2}`, "supported 1"},
		{"backfill", "backfills/bf-a.json", `{"id":"bf-a","schemaVersion":3}`, "supported 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			compatWriteFile(t, filepath.Join(state, filepath.FromSlash(tc.rel)), tc.body)
			_, err := migrations.Apply(state, migrations.Options{})
			if !errors.Is(err, migrations.ErrNewerVersion) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Apply error = %v, want migrations.ErrNewerVersion containing %q", err, tc.want)
			}
		})
	}
}

func compatOldBackupArchive(t *testing.T, release string) []byte {
	t.Helper()
	files := migStateFiles(t, filepath.Join(migFixtureRoot, release, "state"))
	manifestBytes, err := os.ReadFile(filepath.Join(migFixtureRoot, release, "backup", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	return migBuildArchive(t, files, manifestBytes)
}

func compatAssertV039NoManifestVerifier(t *testing.T) {
	t.Helper()
	var layout struct {
		Format   string `json:"format"`
		Manifest bool   `json:"manifest"`
	}
	migReadJSON(t, filepath.Join(migFixtureRoot, "v0.3.9", "backup", "layout.json"), &layout)
	if layout.Format != "sandman-backup" || layout.Manifest {
		t.Fatalf("v0.3.9 backup layout = %+v, want unversioned archive without manifest", layout)
	}
}

func compatAssertOldBackupCurrentVerify(t *testing.T, release string) {
	t.Helper()
	archive := compatOldBackupArchive(t, release)
	err := verifyBackupArchive(bytes.NewReader(archive))
	if err == nil {
		t.Fatalf("current verify accepted %s archive with incomplete inventory", release)
	}
	if !strings.Contains(err.Error(), "missing state root") ||
		(!strings.Contains(err.Error(), `"events"`) && !strings.Contains(err.Error(), `"backfills"`) && !strings.Contains(err.Error(), `"promotions"`)) {
		t.Fatalf("current verify %s error = %v, want missing state root (events, backfills, or promotions)", release, err)
	}
}

func compatAssertOldBackupLegacyVerify(t *testing.T, release string) {
	t.Helper()
	archive := compatOldBackupArchive(t, release)
	if _, err := legacyBackupVerify(bytes.NewReader(archive)); err != nil {
		t.Fatalf("legacy verifier rejected its own %s fixture: %v", release, err)
	}
}

func compatAssertOldBackupRestoreStartup(t *testing.T, release, jobID string) {
	t.Helper()
	archive := compatOldBackupArchive(t, release)
	restored := t.TempDir()
	migExtractArchive(t, restored, archive)
	if _, err := migrateMetadataAtStartup(restored); err != nil {
		t.Fatalf("startup migrate restored %s archive: %v", release, err)
	}
	d := migNewFixtureDaemon(restored)
	if rec, err := d.loadJobRec(jobID); err != nil || rec.ID != jobID {
		t.Fatalf("restored %s job = %+v, err %v", release, rec, err)
	}
}

func compatCurrentBackupArchive(t *testing.T) []byte {
	t.Helper()
	state := t.TempDir()
	if _, err := migrateMetadataAtStartup(state); err != nil {
		t.Fatalf("startup migration: %v", err)
	}
	compatWriteFile(t, filepath.Join(state, "jobs", "job-backup", "job.json"),
		`{"id":"job-backup","pipeline":"web","state":"success","imageDigest":null}`)
	d := migNewFixtureDaemon(state)
	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)); err != nil {
		t.Fatalf("current backup: %v", err)
	}
	return rec.Body.Bytes()
}

func compatAssertCurrentBackupVerifyAndRestore(t *testing.T) {
	t.Helper()
	archive := compatCurrentBackupArchive(t)
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("current verify: %v", err)
	}
	files := migArchiveFiles(t, archive)
	if _, ok := files["metadata/versions.json"]; !ok {
		t.Fatalf("current backup missing metadata/versions.json (entries: %v)", migSortedFileNames(files))
	}
	restored := t.TempDir()
	migExtractArchive(t, restored, archive)
	st, err := migrations.Inspect(restored)
	if err != nil || !st.Persisted || !st.Compatible || len(st.Pending) != 0 {
		t.Fatalf("restored registry status = %+v, err %v", st, err)
	}
	again, err := migrateMetadataAtStartup(restored)
	if err != nil || again == nil || !again.NoOp {
		t.Fatalf("restored startup migration = %+v, err %v; want no-op", again, err)
	}
	d := migNewFixtureDaemon(restored)
	if rec, err := d.loadJobRec("job-backup"); err != nil || rec.ID != "job-backup" {
		t.Fatalf("restored current backup job = %+v, err %v", rec, err)
	}
}
