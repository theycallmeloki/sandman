package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/internal/execution"
	"sandman/internal/worker"
)

const testWorkerToken = "test-worker-token-not-a-secret"

func postHostRegistration(t *testing.T, h http.Handler, name, addr, token string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "addr": addr})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		applyWorkerToken(req, token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertWorkerTokenRejected(t *testing.T, rec *httptest.ResponseRecorder, secret string) {
	t.Helper()
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != workerTokenRealm {
		t.Fatalf("WWW-Authenticate = %q, want %q", got, workerTokenRealm)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "unauthorized" {
		t.Fatalf("401 body = %q (err %v)", rec.Body.String(), err)
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("rejection leaked the token: %q", rec.Body.String())
	}
}

// TestRegisterHostRequiresWorkerToken pins the join/heartbeat gate: with a
// token configured, a missing or wrong token is rejected before any
// registry mutation, a correct one joins and refreshes (heartbeat) the
// host, and an unauthenticated heartbeat cannot change the registered
// address.
func TestRegisterHostRequiresWorkerToken(t *testing.T) {
	d := &daemon{hosts: newHostRegistry(time.Minute), workerToken: testWorkerToken}
	h := hErr(d.registerHostH)

	rec := postHostRegistration(t, h, "worker-1", "10.0.0.2:9595", "")
	assertWorkerTokenRejected(t, rec, testWorkerToken)
	if got := d.hosts.list(); len(got) != 0 {
		t.Fatalf("unauthenticated registration mutated the registry: %+v", got)
	}

	rec = postHostRegistration(t, h, "worker-1", "10.0.0.2:9595", "wrong-"+testWorkerToken)
	assertWorkerTokenRejected(t, rec, testWorkerToken)
	if got := d.hosts.list(); len(got) != 0 {
		t.Fatalf("wrong-token registration mutated the registry: %+v", got)
	}

	rec = postHostRegistration(t, h, "worker-1", "10.0.0.2:9595", testWorkerToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorized registration: status %d body %q", rec.Code, rec.Body.String())
	}
	if got := d.hosts.list(); len(got) != 1 || got[0].Name != "worker-1" || got[0].Addr != "10.0.0.2:9595" {
		t.Fatalf("authorized registration registry = %+v", got)
	}

	// A heartbeat is the same endpoint with the token; it refreshes the
	// registration.
	rec = postHostRegistration(t, h, "worker-1", "10.0.0.3:9595", testWorkerToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorized heartbeat: status %d body %q", rec.Code, rec.Body.String())
	}
	if got := d.hosts.list(); len(got) != 1 || got[0].Addr != "10.0.0.3:9595" {
		t.Fatalf("authorized heartbeat did not refresh the address: %+v", got)
	}

	// The same heartbeat without the token must not mutate the entry.
	rec = postHostRegistration(t, h, "worker-1", "10.0.0.4:9595", "")
	assertWorkerTokenRejected(t, rec, testWorkerToken)
	if got := d.hosts.list(); len(got) != 1 || got[0].Addr != "10.0.0.3:9595" {
		t.Fatalf("unauthenticated heartbeat mutated the registry: %+v", got)
	}

	// The dedicated header is not the only accepted spelling: a standard
	// Authorization: Bearer token works when Basic Auth is not occupying
	// the header.
	body := `{"name":"worker-2","addr":"10.0.0.5:9595"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testWorkerToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Authorization Bearer registration: status %d body %q", rec.Code, rec.Body.String())
	}
}

// TestRegisterHostWorkerTokenDefaultOff pins compatibility: with no token
// configured, an unauthenticated join behaves exactly as it did before the
// feature.
func TestRegisterHostWorkerTokenDefaultOff(t *testing.T) {
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	h := hErr(d.registerHostH)
	rec := postHostRegistration(t, h, "worker-1", "10.0.0.2:9595", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("default-off registration: status %d body %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("default-off registration challenged with %q", got)
	}
	if got := d.hosts.list(); len(got) != 1 {
		t.Fatalf("default-off registration registry = %+v", got)
	}
}

// TestRegisterHostWorkerTokenCoexistsWithBasicAuth pins that the worker
// token does not bypass or replace HTTP Basic Auth: both are required when
// both are configured, and the dedicated header is what lets the worker
// present both credentials at once.
func TestRegisterHostWorkerTokenCoexistsWithBasicAuth(t *testing.T) {
	d := &daemon{
		hosts:       newHostRegistry(time.Minute),
		workerToken: testWorkerToken,
		auth:        authConfig{User: "alice", Password: "s3cret"},
	}
	h := d.apiHandler()

	// Basic Auth alone is not enough when the token is required.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(`{"name":"w","addr":"10.0.0.2:9595"}`))
	req.SetBasicAuth("alice", "s3cret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertWorkerTokenRejected(t, rec, testWorkerToken)

	// The token alone cannot pass HTTP Basic Auth.
	rec = postHostRegistration(t, h, "w", "10.0.0.2:9595", testWorkerToken)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != `Basic realm="sandman"` {
		t.Fatalf("token-only with Basic enabled: status %d challenge %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	if got := d.hosts.list(); len(got) != 0 {
		t.Fatalf("token-only registration mutated the registry: %+v", got)
	}

	// Both credentials together join the fleet.
	body := `{"name":"w","addr":"10.0.0.2:9595"}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(body))
	req.SetBasicAuth("alice", "s3cret")
	applyWorkerToken(req, testWorkerToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("both credentials: status %d body %q", rec.Code, rec.Body.String())
	}
	if got := d.hosts.list(); len(got) != 1 {
		t.Fatalf("both credentials registry = %+v", got)
	}
}

func postExec(t *testing.T, h http.Handler, token string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"cname":"sandman-token-test","image":"alpine","cmd":["true"]}`
	req := httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		applyWorkerToken(req, token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestWorkerExecRequiresWorkerToken pins the direct :9595/exec gate: a
// missing or wrong token is rejected before the body is decoded and before
// any container starts; a correct token still executes.
func TestWorkerExecRequiresWorkerToken(t *testing.T) {
	recFile := filepath.Join(t.TempDir(), "docker-calls")
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"),
		[]byte("#!/bin/sh\necho \"$@\" >> \"$REC\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REC", recFile)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	h := workerExecHandler(testWorkerToken, worker.Executor{Name: "worker-1"})

	rec := postExec(t, h, "")
	assertWorkerTokenRejected(t, rec, testWorkerToken)
	rec = postExec(t, h, "wrong-"+testWorkerToken)
	assertWorkerTokenRejected(t, rec, testWorkerToken)
	if _, err := os.Stat(recFile); err == nil {
		b, _ := os.ReadFile(recFile)
		t.Fatalf("rejected exec still started docker: %s", b)
	}

	rec = postExec(t, h, testWorkerToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorized exec: status %d body %q", rec.Code, rec.Body.String())
	}
	var res execution.ExecResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode exec result: %v (body %q)", err, rec.Body.String())
	}
	if res.Error != "" {
		t.Fatalf("authorized exec error = %q", res.Error)
	}
	if _, err := os.Stat(recFile); err != nil {
		t.Fatalf("authorized exec did not reach docker: %v", err)
	}
	if strings.Contains(rec.Body.String(), testWorkerToken) {
		t.Fatalf("exec response leaked the token: %q", rec.Body.String())
	}
}

// TestWorkerExecWorkerTokenDefaultOff pins the default-off contract for
// the direct endpoint: no configured token means the historical open
// endpoint.
func TestWorkerExecWorkerTokenDefaultOff(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	rec := postExec(t, workerExecHandler("", worker.Executor{Name: "worker-1"}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("default-off exec: status %d body %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("default-off exec challenged with %q", got)
	}
}

// TestExecOnHostSendsWorkerToken pins the control-plane side of placed
// work: execOnHost sends the shared token to the worker, omits it when the
// feature is off, and never leaks it in an unauthorized error.
func TestExecOnHostSendsWorkerToken(t *testing.T) {
	var seen, seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get(workerTokenHeader)
		seenAuth = r.Header.Get("Authorization")
		if requestWorkerToken(r) != testWorkerToken {
			rejectWorkerToken(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(execution.ExecResult{PrimaryCode: 0})
	}))
	defer srv.Close()
	h := &execHost{Name: "worker-1", Addr: strings.TrimPrefix(srv.URL, "http://")}
	req := execution.ExecRequest{Cname: "c", Image: "alpine", Cmd: []string{"true"}}

	d := &daemon{workerToken: testWorkerToken}
	if _, err := d.execOnHost(context.Background(), h, req); err != nil {
		t.Fatalf("execOnHost with token: %v", err)
	}
	if seen != "Bearer "+testWorkerToken {
		t.Fatalf("exec header = %q, want a Bearer token", seen)
	}
	if seenAuth != "Bearer "+testWorkerToken {
		t.Fatalf("exec Authorization = %q, want a standard Bearer fallback", seenAuth)
	}

	// Default off: no token on the wire.
	seen, seenAuth = "", ""
	if _, err := (&daemon{}).execOnHost(context.Background(), h, req); err == nil {
		t.Fatal("execOnHost without a token reached a token-required worker")
	} else if strings.Contains(err.Error(), testWorkerToken) {
		t.Fatalf("unauthorized exec error leaked the token: %v", err)
	}
	if seen != "" || seenAuth != "" {
		t.Fatalf("default-off exec sent headers %q/%q", seen, seenAuth)
	}

	// Wrong token: rejected and not echoed.
	seen = ""
	_, err := (&daemon{workerToken: "wrong-" + testWorkerToken}).execOnHost(context.Background(), h, req)
	if err == nil {
		t.Fatal("execOnHost with a wrong token succeeded")
	}
	if strings.Contains(err.Error(), testWorkerToken) || strings.Contains(err.Error(), "wrong-"+testWorkerToken) {
		t.Fatalf("wrong-token exec error leaked token material: %v", err)
	}
}

// TestRegisterHostSendsWorkerToken pins the worker side of join/heartbeat:
// registration sends the shared token, alongside Basic Auth when the
// control plane requires both, and its error path never includes the
// secret.
func TestRegisterHostSendsWorkerToken(t *testing.T) {
	var seenToken, seenUser, seenPass string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken = r.Header.Get(workerTokenHeader)
		seenUser, seenPass, _ = r.BasicAuth()
		if requestWorkerToken(r) != testWorkerToken {
			rejectWorkerToken(w)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || u != "worker-user" || p != "worker-pass" {
			w.Header().Set("WWW-Authenticate", `Basic realm="sandman"`)
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	cfg := authConfig{User: "worker-user", Password: "worker-pass"}
	if err := registerHost(srv.URL, "worker-1", "10.0.0.2:9595", nil, nil, cfg, testWorkerToken); err != nil {
		t.Fatalf("registerHost with Basic Auth and worker token: %v", err)
	}
	if seenToken != "Bearer "+testWorkerToken {
		t.Fatalf("registration header = %q, want a Bearer token", seenToken)
	}
	if seenUser != cfg.User || seenPass != cfg.Password {
		t.Fatalf("registration Basic Auth = %q/%q", seenUser, seenPass)
	}

	// Missing token: rejected, and the returned error must not carry the
	// secret (the server's body does not either).
	err := registerHost(srv.URL, "worker-1", "10.0.0.2:9595", nil, nil, cfg, "")
	if err == nil {
		t.Fatal("registerHost without a required token succeeded")
	}
	if strings.Contains(err.Error(), testWorkerToken) || strings.Contains(err.Error(), cfg.Password) {
		t.Fatalf("registration error leaked credentials: %v", err)
	}
}

// TestExecOnWorkerSendsTokenFromEnv pins the ad-hoc CLI path
// (`sandman run --worker`): it reads SANDMAN_WORKER_TOKEN and authenticates
// the direct exec, staying header-free when the variable is unset.
func TestExecOnWorkerSendsTokenFromEnv(t *testing.T) {
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get(workerTokenHeader)
		if requestWorkerToken(r) != testWorkerToken {
			rejectWorkerToken(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(execution.ExecResult{PrimaryCode: 0, Log: "ok\n"})
	}))
	defer srv.Close()

	req := adhocExecRequest("worker-1", "alpine", nil, []string{"true"})
	var out strings.Builder

	t.Setenv(workerTokenEnv, testWorkerToken)
	if _, err := execOnWorker(context.Background(), srv.URL, req, &out); err != nil {
		t.Fatalf("execOnWorker with token: %v", err)
	}
	if seen != "Bearer "+testWorkerToken {
		t.Fatalf("ad-hoc exec header = %q, want a Bearer token", seen)
	}

	// Wrong env token: rejected with a generic error and no secret.
	t.Setenv(workerTokenEnv, "wrong-"+testWorkerToken)
	if _, err := execOnWorker(context.Background(), srv.URL, req, io.Discard); err == nil {
		t.Fatal("execOnWorker with a wrong token succeeded")
	} else if strings.Contains(err.Error(), testWorkerToken) || strings.Contains(err.Error(), "wrong-"+testWorkerToken) {
		t.Fatalf("ad-hoc exec error leaked token material: %v", err)
	}

	// Default off: no Authorization/token header at all.
	t.Setenv(workerTokenEnv, "")
	if _, err := execOnWorker(context.Background(), srv.URL, req, io.Discard); err == nil {
		t.Fatal("default-off exec reached a token-required worker")
	}
	if seen != "" {
		t.Fatalf("default-off ad-hoc exec sent header %q", seen)
	}
}
