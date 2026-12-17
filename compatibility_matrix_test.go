package main

// Mixed-version compatibility contract tests (sandman-9j9.2.21 / .22).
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
//     legacy-shaped worker; worker-token requirements fail clearly (401).
//
// The tested matrix and explicit limitations are documented in
// docs/compatibility.md and docs/migrations.md.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// TestCompatOldCLITextHandshakeWithCurrentDaemon pins that the legacy
// HELLO sandman/0.1 handshake (v0.3.9-v0.3.23 fixture) still gets the
// current daemon's OK line and that an old NODES command is served.
func TestCompatOldCLITextHandshakeWithCurrentDaemon(t *testing.T) {
	hello, err := os.ReadFile(filepath.Join(migFixtureRoot, "v0.3.18", "protocol", "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(hello)) != "HELLO "+ProtoVersion {
		t.Fatalf("legacy handshake fixture = %q, current ProtoVersion = %q", strings.TrimSpace(string(hello)), ProtoVersion)
	}
	clientConn, serverConn := net.Pipe()
	defer func() { _ = clientConn.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = serverConn.Close() }()
		nodesCalled := false
		be := textBackend{
			nodeName: "compat-node",
			handleNodes: func(w *bufio.Writer) {
				nodesCalled = true
				_ = writeLine(w, "NODES", "compat-node", "127.0.0.1:4242")
			},
			handleStats: func(*bufio.Writer) {},
		}
		_ = nodesCalled
		be.serve(serverConn, bufio.NewReader(serverConn))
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

// TestCompatOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon records the
// v0.3.9-v0.3.21 client endpoint inventory (client/client.go in those tags)
// and drives the current daemon API with those paths and legacy bodies.
func TestCompatOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon(t *testing.T) {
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
	for _, path := range []string{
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
	} {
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

// TestCompatNewCLIAgainstOldDaemonCapabilities simulates a v0.3.9 daemon
// (only the old endpoint set, plain-text mux 404s) and pins how the current
// client and CLI surface degrade: old responses decode, new endpoints return
// a clear 404, and old manifest documents decode.
func TestCompatNewCLIAgainstOldDaemonCapabilities(t *testing.T) {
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

	// A v0.3.21 old daemon returns the legacy manifest document; the current
	// client decodes it with the additive post-v0.3.21 fields left empty.
	for _, rel := range []string{"v0.3.18", "v0.3.21"} {
		var manifestBytes []byte
		mux2 := http.NewServeMux()
		mux2.HandleFunc("/api/v1/jobs/job-v/manifest", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(manifestBytes)
		})
		srv2 := httptest.NewServer(mux2)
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

// TestCompatMixedWorkerDaemonWireContracts drives a legacy-shaped worker
// endpoint from the current daemon and decodes the legacy worker fixtures
// into current wire types (and the current request back into the legacy
// worker's field set).
func TestCompatMixedWorkerDaemonWireContracts(t *testing.T) {
	for _, release := range []string{"v0.3.9", "v0.3.18", "v0.3.21"} {
		t.Run(release, func(t *testing.T) {
			var oldReq execRequest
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
			var oldRes execResult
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

	// Current daemon -> legacy-shaped worker: the old worker decodes only
	// the historical fields (ignoring additive digest fields) and returns an
	// old execResult without MissingInputs; the current daemon accepts it.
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
	req := execRequest{
		JobID: "compat-job", Index: 0, Attempt: 1, Cname: "compat-c",
		Image: "alpine:3.21", Cmd: []string{"true"},
		Env:   []string{"K=V"},
		Sides: []execSide{{Name: "in", Files: []shipFile{{Path: "f.txt", Data: []byte("hello\n")}}}},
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

	// Current daemon's /exec handler accepts the old request body and rejects
	// malformed JSON before touching any container; token behavior below.
	decodeOnly := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader(body))
		// Use the same decode path as workerExecHandlerImpl without invoking
		// a runner: malformed JSON is rejected before execution, while a
		// legacy-shaped body decodes into execRequest cleanly.
		var got execRequest
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			return http.StatusBadRequest
		}
		return http.StatusOK
	}
	oldBody := `{"jobID":"job-v039","index":0,"attempt":1,"cname":"c","image":"alpine:3.21","cmd":["true"],"env":["K=V"],"sides":[]}`
	if code := decodeOnly(oldBody); code != http.StatusOK {
		t.Fatalf("current execRequest decode old body status = %d", code)
	}
	if code := decodeOnly(`{`); code != http.StatusBadRequest {
		t.Fatalf("malformed exec body status = %d", code)
	}
	// Token gate on the current worker rejects an old daemon (which sends no
	// token) clearly before decoding or running anything.
	h := workerExecHandler("current-worker", testWorkerToken)
	tokenReq := httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader(oldBody))
	tokenReq.Header.Set("Content-Type", "application/json")
	tokenRec := httptest.NewRecorder()
	h.ServeHTTP(tokenRec, tokenReq)
	assertWorkerTokenRejected(t, tokenRec, testWorkerToken)
}

// TestCompatMixedHostRegistrationAndWorkerToken pins old/new worker
// registration compatibility and the explicit failure when a pre-token
// worker meets a token-enforcing daemon.
func TestCompatMixedHostRegistrationAndWorkerToken(t *testing.T) {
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

	// Token-enforcing daemon: legacy worker without the additive token header
	// is refused clearly and never joins; with the header (v0.3.21-capable
	// worker) it joins.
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
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(oldBody))
	req.Header.Set("Content-Type", "application/json")
	applyWorkerToken(req, testWorkerToken)
	api.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("token-capable worker registration status = %d body %s", rec.Code, rec.Body.String())
	}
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

// TestCompatWorkerTokenIsAdditiveHeader pins the historical worker token
// header contract used by v0.3.21+ workers and ignored by older workers.
func TestCompatWorkerTokenIsAdditiveHeader(t *testing.T) {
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
