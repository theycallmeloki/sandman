package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	"sandman/internal/project"
)

// projectContextGuard wraps a test control-plane handler to count requests
// and enforce/record HTTP Basic Auth.
type projectContextGuard struct {
	mu             sync.Mutex
	next           http.Handler
	requests       int
	unauthorized   int
	requireAuth    bool
	wantUser       string
	wantPass       string
	unexpectedAuth bool
	lastUser       string
	lastPass       string
	authSeen       bool
}

func newProjectContextGuard(next http.Handler, requireAuth bool, user, pass string) *projectContextGuard {
	return &projectContextGuard{next: next, requireAuth: requireAuth, wantUser: user, wantPass: pass}
}

func (g *projectContextGuard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.requests++
	g.mu.Unlock()
	user, pass, ok := r.BasicAuth()
	auth := r.Header.Get("Authorization")
	if g.requireAuth {
		if !ok || user != g.wantUser || pass != g.wantPass {
			g.mu.Lock()
			g.unauthorized++
			g.mu.Unlock()
			w.Header().Set("WWW-Authenticate", `Basic realm="sandman"`)
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
	} else if auth != "" {
		g.mu.Lock()
		g.unexpectedAuth = true
		g.mu.Unlock()
	}
	g.mu.Lock()
	g.authSeen = auth != ""
	g.lastUser, g.lastPass = user, pass
	g.mu.Unlock()
	g.next.ServeHTTP(w, r)
}

func (g *projectContextGuard) requestCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests
}

func (g *projectContextGuard) unauthorizedCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.unauthorized
}

func (g *projectContextGuard) creds() (user, pass string, seen bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lastUser, g.lastPass, g.authSeen
}

func (g *projectContextGuard) hadUnexpectedAuth() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.unexpectedAuth
}

func writeProjectAt(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "sandman.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeProjectContextsFile(t *testing.T, projectDir, content string) string {
	t.Helper()
	path := filepath.Join(projectDir, ".sandman", "contexts.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func contextServerAddr(ts *httptest.Server) string {
	return strings.TrimPrefix(ts.URL, "http://")
}

func contextYAML(devAddr, prodAddr string, extraProd string) string {
	return fmt.Sprintf(`apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: %s
    project: ml-demo
  prod:
    address: %s
    project: ml-demo
%s`, devAddr, prodAddr, extraProd)
}

func assertContextObjectKeys(t *testing.T, label, rawJSON string) map[string]json.RawMessage {
	t.Helper()
	obj := decodeJSONObject(t, label, rawJSON)
	contextRaw, ok := obj["context"]
	if !ok {
		t.Fatalf("%s JSON missing top-level context: %s", label, rawJSON)
	}
	var ctx map[string]json.RawMessage
	if err := json.Unmarshal(contextRaw, &ctx); err != nil {
		t.Fatalf("%s context object is not JSON: %v", label, err)
	}
	want := []string{"authConfigured", "authSource", "address", "name", "project"}
	if len(ctx) != len(want) {
		t.Fatalf("%s context keys = %v, want %v", label, ctx, want)
	}
	for _, k := range want {
		if _, ok := ctx[k]; !ok {
			t.Fatalf("%s context missing key %q: %s", label, k, contextRaw)
		}
	}
	return ctx
}

func TestProjectContextPlanApplySelectionAndStableJSON(t *testing.T) {
	const sentinel = "ctx-prod-sentinel-password"

	devState := newCLIFakeServer()
	devGuard := newProjectContextGuard(devState.handler(), false, "", "")
	devTS := httptest.NewServer(devGuard)
	defer devTS.Close()
	prodState := newCLIFakeServer()
	prodState.secrets["registry-token"] = true
	prodGuard := newProjectContextGuard(prodState.handler(), true, "sandman", sentinel)
	prodTS := httptest.NewServer(prodGuard)
	defer prodTS.Close()

	dir := t.TempDir()
	projectPath := writeProjectAt(t, dir, cliProjectYAML("python train.py"))
	contextsPath := writeProjectContextsFile(t, dir, contextYAML(
		contextServerAddr(devTS), contextServerAddr(prodTS),
		`    authUser: sandman
    authPasswordEnv: SANDMAN_PROD_PASSWORD
`))

	oldAddr, oldUser, oldPass := addr, authUser, authPass
	t.Cleanup(func() { addr, authUser, authPass = oldAddr, oldUser, oldPass })
	SetAddr("127.0.0.1:1")
	SetAuth("global-env-user", "global-env-pass")
	t.Setenv("SANDMAN_ADDR", "127.0.0.1:1")
	t.Setenv("SANDMAN_AUTH_USER", "global-env-user")
	t.Setenv("SANDMAN_AUTH_PASSWORD", "global-env-pass")
	t.Setenv("SANDMAN_AUTH_PASSWORD_FILE", "")
	t.Setenv("SANDMAN_PROD_PASSWORD", sentinel)

	// plan --context dev: selected dev daemon only, global env ignored.
	out, errOut, err := runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "dev", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("plan --context dev: %v stderr=%s", err, errOut)
	}
	devReqs, prodReqs := devGuard.requestCount(), prodGuard.requestCount()
	if devReqs == 0 || prodReqs != 0 {
		t.Fatalf("plan dev requests dev=%d prod=%d", devReqs, prodReqs)
	}
	if devGuard.hadUnexpectedAuth() || devGuard.unauthorizedCount() != 0 {
		t.Fatalf("dev context sent unexpected auth")
	}
	if devState.mutations != 0 {
		t.Fatalf("plan mutated dev state: %d", devState.mutations)
	}
	var devPlan project.Plan
	if err := json.Unmarshal([]byte(out), &devPlan); err != nil {
		t.Fatalf("plan dev JSON: %v\n%s", err, out)
	}
	if devPlan.Context == nil || devPlan.Context.Name != "dev" ||
		devPlan.Context.Address != contextServerAddr(devTS) ||
		devPlan.Context.Project != "ml-demo" ||
		devPlan.Context.AuthConfigured || devPlan.Context.AuthSource != "none" {
		t.Fatalf("plan dev context = %+v", devPlan.Context)
	}
	assertContextObjectKeys(t, "plan dev", out)
	for _, leak := range []string{sentinel, "global-env-pass", "global-env-user", "SANDMAN_PROD_PASSWORD", "authUser"} {
		if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
			t.Fatalf("plan dev output leaked %q:\n%s\n%s", leak, out, errOut)
		}
	}

	// plan --context prod: selected prod daemon only, named env password used.
	out, errOut, err = runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "prod", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("plan --context prod: %v stderr=%s", err, errOut)
	}
	if devGuard.requestCount() != devReqs || prodGuard.requestCount() <= prodReqs {
		t.Fatalf("plan prod hit wrong daemon: dev=%d->%d prod=%d->%d",
			devReqs, devGuard.requestCount(), prodReqs, prodGuard.requestCount())
	}
	user, pass, seen := prodGuard.creds()
	if !seen || user != "sandman" || pass != sentinel {
		t.Fatalf("prod auth = user=%q pass=%q seen=%v", user, pass, seen)
	}
	if prodState.mutations != 0 {
		t.Fatalf("plan mutated prod state: %d", prodState.mutations)
	}
	var prodPlan project.Plan
	if err := json.Unmarshal([]byte(out), &prodPlan); err != nil {
		t.Fatalf("plan prod JSON: %v\n%s", err, out)
	}
	if prodPlan.Context == nil || prodPlan.Context.Name != "prod" ||
		prodPlan.Context.Address != contextServerAddr(prodTS) ||
		prodPlan.Context.Project != "ml-demo" ||
		!prodPlan.Context.AuthConfigured || prodPlan.Context.AuthSource != "env" {
		t.Fatalf("plan prod context = %+v", prodPlan.Context)
	}
	assertContextObjectKeys(t, "plan prod", out)
	for _, leak := range []string{sentinel, "global-env-pass", "global-env-user", "SANDMAN_PROD_PASSWORD", "authUser"} {
		if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
			t.Fatalf("plan prod output leaked %q:\n%s\n%s", leak, out, errOut)
		}
	}

	// Human plan adds the context line.
	out, errOut, err = runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "dev")
	if err != nil || errOut != "" {
		t.Fatalf("human plan --context dev: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(out, "context: dev ("+contextServerAddr(devTS)+")") {
		t.Fatalf("human plan missing context line:\n%s", out)
	}

	// apply --context prod stages the deployment on prod only.
	prodReqs = prodGuard.requestCount()
	devReqs = devGuard.requestCount()
	out, errOut, err = runCLIProjectCmd(t, newApplyCmd(), projectPath, "--context", "prod", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("apply --context prod: %v stderr=%s", err, errOut)
	}
	var applyRes project.ApplyResult
	if err := json.Unmarshal([]byte(out), &applyRes); err != nil {
		t.Fatalf("apply prod JSON: %v\n%s", err, out)
	}
	if applyRes.Context == nil || applyRes.Context.Name != "prod" ||
		!applyRes.Context.AuthConfigured || applyRes.Context.AuthSource != "env" {
		t.Fatalf("apply prod context = %+v", applyRes.Context)
	}
	assertContextObjectKeys(t, "apply prod", out)
	if !prodState.repos["raw-data"] || prodState.pipelines["train"].Version != 1 {
		t.Fatalf("prod state after apply: repos=%v pipelines=%v", prodState.repos, prodState.pipelines)
	}
	if len(devState.repos) != 0 || devState.mutations != 0 || devGuard.requestCount() != devReqs {
		t.Fatalf("apply prod touched dev: repos=%v mutations=%d reqs=%d->%d",
			devState.repos, devState.mutations, devReqs, devGuard.requestCount())
	}
	if prodGuard.requestCount() <= prodReqs {
		t.Fatalf("apply prod did not contact prod")
	}
	if strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
		t.Fatalf("apply prod output leaked sentinel")
	}

	// Human apply rerun (no-op) carries the context line.
	out, errOut, err = runCLIProjectCmd(t, newApplyCmd(), projectPath, "--context", "prod")
	if err != nil || errOut != "" {
		t.Fatalf("human apply rerun: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(out, "no changes") || !strings.Contains(out, "context: prod ("+contextServerAddr(prodTS)+")") {
		t.Fatalf("human apply rerun output:\n%s", out)
	}

	// Without --context, existing behavior and JSON shape are unchanged.
	SetAddr(contextServerAddr(devTS))
	SetAuth("", "")
	out, errOut, err = runCLIProjectCmd(t, newPlanCmd(), projectPath, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("no-context plan --json: %v stderr=%s", err, errOut)
	}
	obj := decodeJSONObject(t, "no-context plan", out)
	if _, ok := obj["context"]; ok {
		t.Fatalf("no-context plan JSON must omit context: %s", out)
	}
	var plainPlan project.Plan
	if err := json.Unmarshal([]byte(out), &plainPlan); err != nil || plainPlan.Context != nil {
		t.Fatalf("no-context plan context = %+v err=%v", plainPlan.Context, err)
	}
	out, _, err = runCLIProjectCmd(t, newPlanCmd(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "context:") {
		t.Fatalf("no-context human plan printed context line:\n%s", out)
	}

	// Unknown context name -> not_found, exit 1, no daemon contact.
	devReqs, prodReqs = devGuard.requestCount(), prodGuard.requestCount()
	_, errOut, err = runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "nope", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("unknown context err=%v exit=%d", err, ExitCode(err))
	}
	env := assertEnvelope(t, "unknown context", errOut, ErrorCodeNotFound, 1, 0)
	for _, want := range []string{`context "nope" not found`, contextsPath, "available: dev, prod"} {
		if !strings.Contains(env.Error.Message, want) {
			t.Fatalf("unknown context message missing %q: %s", want, env.Error.Message)
		}
	}
	if devGuard.requestCount() != devReqs || prodGuard.requestCount() != prodReqs {
		t.Fatalf("unknown context contacted a daemon")
	}

	// Missing contexts file when --context is requested -> not_found, exit 1.
	noCtxDir := t.TempDir()
	noCtxProject := writeProjectAt(t, noCtxDir, cliProjectYAML("python train.py"))
	_, errOut, err = runCLIProjectCmd(t, newPlanCmd(), noCtxProject, "--context", "prod", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("missing contexts file err=%v exit=%d", err, ExitCode(err))
	}
	env = assertEnvelope(t, "missing contexts file", errOut, ErrorCodeNotFound, 1, 0)
	if !strings.Contains(env.Error.Message, "contexts file") || !strings.Contains(env.Error.Message, "not found") {
		t.Fatalf("missing contexts file message = %q", env.Error.Message)
	}
	if devGuard.requestCount() != devReqs || prodGuard.requestCount() != prodReqs {
		t.Fatalf("missing contexts file contacted a daemon")
	}
}

func TestProjectContextStatusSelection(t *testing.T) {
	const sentinel = "ctx-status-prod-sentinel"
	dir := t.TempDir()
	projectPath := writeProjectAt(t, dir, cliProjectYAML("python train.py"))

	devSrv := newStatusHTTPServer()
	devSrv.health = client.HealthReport{SchemaVersion: client.HealthSchemaVersion, Status: client.HealthStatusHealthy}
	seedStatusDeployed(t, devSrv, projectPath)
	devGuard := newProjectContextGuard(devSrv, false, "", "")
	devTS := httptest.NewServer(devGuard)
	defer devTS.Close()

	prodSrv := newStatusHTTPServer()
	prodSrv.health = client.HealthReport{SchemaVersion: client.HealthSchemaVersion, Status: client.HealthStatusHealthy}
	seedStatusDeployed(t, prodSrv, projectPath)
	prodGuard := newProjectContextGuard(prodSrv, true, "sandman", sentinel)
	prodTS := httptest.NewServer(prodGuard)
	defer prodTS.Close()

	writeProjectContextsFile(t, dir, contextYAML(
		contextServerAddr(devTS), contextServerAddr(prodTS),
		`    authUser: sandman
    authPasswordEnv: SANDMAN_PROD_PASSWORD
`))
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	t.Cleanup(func() { addr, authUser, authPass = oldAddr, oldUser, oldPass })
	SetAddr("127.0.0.1:1")
	SetAuth("global-env-user", "global-env-pass")
	t.Setenv("SANDMAN_ADDR", "127.0.0.1:1")
	t.Setenv("SANDMAN_AUTH_USER", "global-env-user")
	t.Setenv("SANDMAN_AUTH_PASSWORD", "global-env-pass")
	t.Setenv("SANDMAN_AUTH_PASSWORD_FILE", "")
	t.Setenv("SANDMAN_PROD_PASSWORD", sentinel)

	out, errOut, err := runCLIProjectCmd(t, newProjectStatusCmd(), projectPath, "--context", "dev", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("status --context dev: %v stderr=%s", err, errOut)
	}
	if devGuard.requestCount() == 0 || prodGuard.requestCount() != 0 {
		t.Fatalf("status dev requests dev=%d prod=%d", devGuard.requestCount(), prodGuard.requestCount())
	}
	if devGuard.hadUnexpectedAuth() {
		t.Fatal("status dev context sent global auth")
	}
	var rep project.StatusReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("status dev JSON: %v\n%s", err, out)
	}
	if rep.Status != project.StatusInSync || rep.Context == nil || rep.Context.Name != "dev" ||
		rep.Context.AuthConfigured || rep.Context.AuthSource != "none" {
		t.Fatalf("status dev report = %+v context=%+v", rep, rep.Context)
	}
	assertContextObjectKeys(t, "status dev", out)

	devReqs := devGuard.requestCount()
	out, errOut, err = runCLIProjectCmd(t, newProjectStatusCmd(), projectPath, "--context", "prod", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("status --context prod: %v stderr=%s", err, errOut)
	}
	if prodGuard.requestCount() == 0 || devGuard.requestCount() != devReqs {
		t.Fatalf("status prod hit wrong daemon: dev=%d->%d prod=%d",
			devReqs, devGuard.requestCount(), prodGuard.requestCount())
	}
	user, pass, seen := prodGuard.creds()
	if !seen || user != "sandman" || pass != sentinel {
		t.Fatalf("status prod auth = %q/%q seen=%v", user, pass, seen)
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("status prod JSON: %v\n%s", err, out)
	}
	if rep.Status != project.StatusInSync || rep.Context == nil || rep.Context.Name != "prod" ||
		!rep.Context.AuthConfigured || rep.Context.AuthSource != "env" {
		t.Fatalf("status prod report = %+v context=%+v", rep, rep.Context)
	}
	assertContextObjectKeys(t, "status prod", out)
	for _, leak := range []string{sentinel, "global-env-pass", "global-env-user", "SANDMAN_PROD_PASSWORD", "authUser"} {
		if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
			t.Fatalf("status prod output leaked %q", leak)
		}
	}

	out, errOut, err = runCLIProjectCmd(t, newProjectStatusCmd(), projectPath, "--context", "prod")
	if err != nil || errOut != "" {
		t.Fatalf("human status --context prod: %v stderr=%s", err, errOut)
	}
	if !strings.Contains(out, "status: in-sync") ||
		!strings.Contains(out, "context: prod ("+contextServerAddr(prodTS)+")") {
		t.Fatalf("human status output:\n%s", out)
	}

	// No-context status keeps the existing shape.
	SetAddr(contextServerAddr(devTS))
	SetAuth("", "")
	out, errOut, err = runCLIProjectCmd(t, newProjectStatusCmd(), projectPath, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("no-context status: %v stderr=%s", err, errOut)
	}
	obj := decodeJSONObject(t, "no-context status", out)
	if _, ok := obj["context"]; ok {
		t.Fatalf("no-context status JSON must omit context: %s", out)
	}
	var noCtxRep project.StatusReport
	if err := json.Unmarshal([]byte(out), &noCtxRep); err != nil || noCtxRep.Context != nil {
		t.Fatalf("no-context status context=%+v err=%v", noCtxRep.Context, err)
	}

	// Unknown context on status -> not_found exit 1, no daemon contact.
	devReqs, prodReqs := devGuard.requestCount(), prodGuard.requestCount()
	_, errOut, err = runCLIProjectCmd(t, newProjectStatusCmd(), projectPath, "--context", "missing", "--json")
	if err == nil || ExitCode(err) != 1 {
		t.Fatalf("status unknown context err=%v exit=%d", err, ExitCode(err))
	}
	assertEnvelope(t, "status unknown context", errOut, ErrorCodeNotFound, 1, 0)
	if devGuard.requestCount() != devReqs || prodGuard.requestCount() != prodReqs {
		t.Fatalf("status unknown context contacted a daemon")
	}
}

func TestProjectContextAuthFileRelativeAndPrecedence(t *testing.T) {
	const sentinel = "ctx-file-sentinel-password"
	dir := t.TempDir()
	projectPath := writeProjectAt(t, dir, cliProjectYAML("python train.py"))
	prodState := newCLIFakeServer()
	prodGuard := newProjectContextGuard(prodState.handler(), true, "sandman", sentinel)
	prodTS := httptest.NewServer(prodGuard)
	defer prodTS.Close()

	contextsDir := t.TempDir()
	contextsPath := filepath.Join(contextsDir, "custom-contexts.yaml")
	if err := os.WriteFile(contextsPath, []byte(fmt.Sprintf(`apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  production:
    address: %s
    project: ml-demo
    authUser: sandman
    authPasswordFile: prod.pw
`, contextServerAddr(prodTS))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contextsDir, "prod.pw"), []byte(sentinel+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	oldAddr, oldUser, oldPass := addr, authUser, authPass
	t.Cleanup(func() { addr, authUser, authPass = oldAddr, oldUser, oldPass })
	SetAddr("127.0.0.1:1")
	SetAuth("global-env-user", "global-env-pass")
	t.Setenv("SANDMAN_ADDR", "127.0.0.1:1")
	t.Setenv("SANDMAN_AUTH_USER", "global-env-user")
	t.Setenv("SANDMAN_AUTH_PASSWORD", "global-env-pass")
	t.Setenv("SANDMAN_AUTH_PASSWORD_FILE", "")

	out, errOut, err := runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "production", "--contexts-file", contextsPath, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("plan --context production --contexts-file: %v stderr=%s", err, errOut)
	}
	if prodGuard.requestCount() == 0 || prodGuard.unauthorizedCount() != 0 {
		t.Fatalf("prod requests=%d unauthorized=%d", prodGuard.requestCount(), prodGuard.unauthorizedCount())
	}
	user, pass, seen := prodGuard.creds()
	if !seen || user != "sandman" || pass != sentinel {
		t.Fatalf("prod auth = %q/%q seen=%v", user, pass, seen)
	}
	var pl project.Plan
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatal(err)
	}
	if pl.Context == nil || pl.Context.AuthSource != "file" || !pl.Context.AuthConfigured {
		t.Fatalf("prod file context = %+v", pl.Context)
	}
	assertContextObjectKeys(t, "plan file-auth", out)
	for _, leak := range []string{sentinel, "global-env-pass", "global-env-user", "prod.pw"} {
		if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
			t.Fatalf("file-auth output leaked %q:\n%s", leak, out)
		}
	}
}

func TestProjectContextValidationErrorsBeforeNetwork(t *testing.T) {
	const sentinel = "ctx-literal-secret-sentinel"
	state := newCLIFakeServer()
	guard := newProjectContextGuard(state.handler(), false, "", "")
	ts := httptest.NewServer(guard)
	defer ts.Close()
	addrThere := contextServerAddr(ts)

	cases := []struct {
		name     string
		contexts string
		context  string
		code     string
		contains []string
	}{
		{
			name:     "malformed yaml",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts: [\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"invalid YAML"},
		},
		{
			name:     "unknown field",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: " + addrThere + "\n    extra: x\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"unknown field", "extra"},
		},
		{
			name:     "literal password",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: " + addrThere + "\n    password: " + sentinel + "\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"literal credential", "authPasswordEnv", "authPasswordFile"},
		},
		{
			name:     "literal token",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: " + addrThere + "\n    token: " + sentinel + "\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"literal credential"},
		},
		{
			name:     "bad address",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: http://user:" + sentinel + "@127.0.0.1:4242\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"invalid address", "host:port"},
		},
		{
			name:     "both auth sources",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: " + addrThere + "\n    authUser: u\n    authPasswordEnv: SOME_PW\n    authPasswordFile: /run/pw\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"both authPasswordEnv and authPasswordFile", "exactly one"},
		},
		{
			name:     "missing auth env",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: " + addrThere + "\n    project: ml-demo\n    authUser: u\n    authPasswordEnv: SANDMAN_CONTEXT_UNSET_PASSWORD\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"SANDMAN_CONTEXT_UNSET_PASSWORD", "not set or is empty"},
		},
		{
			name:     "missing auth file",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: " + addrThere + "\n    project: ml-demo\n    authUser: u\n    authPasswordFile: absent.pw\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"authPasswordFile", "absent.pw"},
		},
		{
			name:     "project mismatch",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: " + addrThere + "\n    project: other-project\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{`expects project "other-project"`, `declares "ml-demo"`},
		},
		{
			name:     "unknown api version",
			contexts: "apiVersion: sandman.contexts/v2\nkind: Contexts\ncontexts: {}\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"unsupported apiVersion"},
		},
		{
			name:     "wrong type",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: 4242\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"expected a string"},
		},
		{
			name:     "duplicate key",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  prod:\n    address: " + addrThere + "\n    address: " + addrThere + "\n",
			context:  "prod",
			code:     ErrorCodeValidation,
			contains: []string{"declared more than once"},
		},
		{
			name:     "unknown context name",
			contexts: "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  dev:\n    address: " + addrThere + "\n",
			context:  "prod",
			code:     ErrorCodeNotFound,
			contains: []string{`context "prod" not found`, "available: dev"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			projectPath := writeProjectAt(t, dir, cliProjectYAML("python train.py"))
			writeProjectContextsFile(t, dir, tc.contexts)
			if tc.name == "missing auth env" {
				t.Setenv("SANDMAN_CONTEXT_UNSET_PASSWORD", "")
			}
			before := guard.requestCount()
			out, errOut, err := runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", tc.context, "--json")
			if err == nil || ExitCode(err) != 1 {
				t.Fatalf("err=%v exit=%d out=%s errOut=%s", err, ExitCode(err), out, errOut)
			}
			env := assertEnvelope(t, tc.name, errOut, tc.code, 1, 0)
			for _, want := range tc.contains {
				if !strings.Contains(env.Error.Message, want) {
					t.Fatalf("message missing %q: %s", want, env.Error.Message)
				}
			}
			if strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
				t.Fatalf("output leaked literal secret sentinel")
			}
			if guard.requestCount() != before {
				t.Fatalf("validation failure contacted daemon (%d -> %d)", before, guard.requestCount())
			}
		})
	}
	t.Setenv("SANDMAN_CONTEXT_UNSET_PASSWORD", "")

	// Missing contexts file -> not_found before network.
	t.Run("missing contexts file", func(t *testing.T) {
		dir := t.TempDir()
		projectPath := writeProjectAt(t, dir, cliProjectYAML("python train.py"))
		before := guard.requestCount()
		_, errOut, err := runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "prod", "--json")
		if err == nil || ExitCode(err) != 1 {
			t.Fatalf("err=%v exit=%d", err, ExitCode(err))
		}
		assertEnvelope(t, "missing contexts file", errOut, ErrorCodeNotFound, 1, 0)
		if guard.requestCount() != before {
			t.Fatal("missing contexts file contacted daemon")
		}
	})

	// Error ordering: an invalid project fails before a missing context.
	t.Run("invalid project before missing context", func(t *testing.T) {
		dir := t.TempDir()
		projectPath := writeProjectAt(t, dir, "apiVersion: sandman/v1\nkind: Project\nname: bad/name\n")
		_, errOut, err := runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "prod", "--json")
		if err == nil || ExitCode(err) != 1 {
			t.Fatalf("err=%v exit=%d", err, ExitCode(err))
		}
		env := assertEnvelope(t, "invalid project", errOut, ErrorCodeValidation, 1, 0)
		if strings.Contains(env.Error.Message, "contexts file") {
			t.Fatalf("invalid project was preempted by context error: %s", env.Error.Message)
		}
		if !strings.Contains(env.Error.Message, "sandman.yaml") {
			t.Fatalf("invalid project error should name project file: %s", env.Error.Message)
		}
	})

	// Flag conflicts -> usage_error exit 2 before project/context reads.
	conflictDir := t.TempDir()
	conflictProject := writeProjectAt(t, conflictDir, "not even valid yaml: [")
	pwFile := filepath.Join(conflictDir, "pw")
	if err := os.WriteFile(pwFile, []byte("pw"), 0o600); err != nil {
		t.Fatal(err)
	}
	conflictCases := []struct {
		name string
		args []string
	}{
		{"context with after-verb addr", []string{"plan", conflictProject, "--context", "prod", "--json", "--addr", "127.0.0.1:1"}},
		{"context with leading addr", []string{"-addr", "127.0.0.1:1", "plan", conflictProject, "--context", "prod", "--json"}},
		{"context with after-verb auth flags", []string{"plan", conflictProject, "--context", "prod", "--json", "--auth-user", "u", "--auth-password", "p"}},
		{"context with leading auth flags", []string{"-auth-user", "u", "-auth-password", "p", "plan", conflictProject, "--context", "prod", "--json"}},
		{"context with auth password file", []string{"plan", conflictProject, "--context", "prod", "--json", "--auth-user", "u", "--auth-password-file", pwFile}},
		{"context with only auth user", []string{"plan", conflictProject, "--context", "prod", "--json", "--auth-user", "u"}},
		{"context with only auth password", []string{"plan", conflictProject, "--context", "prod", "--json", "--auth-password", "p"}},
		{"context with only auth password file", []string{"plan", conflictProject, "--context", "prod", "--json", "--auth-password-file", pwFile}},
		{"contexts file without context", []string{"plan", conflictProject, "--contexts-file", filepath.Join(conflictDir, "contexts.yaml"), "--json"}},
		{"empty context name", []string{"plan", conflictProject, "--context", "", "--json"}},
	}
	for _, tc := range conflictCases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, code := runSandmanBinary(t, cleanSandmanEnv(), tc.args...)
			if code != 2 {
				t.Fatalf("exit=%d want 2 out=%s stderr=%s", code, out, errOut)
			}
			env := assertEnvelope(t, tc.name, errOut, ErrorCodeUsage, 2, 0)
			if strings.Contains(env.Error.Message, "contexts file") {
				t.Fatalf("flag conflict should be reported before contexts: %s", env.Error.Message)
			}
		})
	}
}

func TestProjectContextBinaryEnvIgnoredAndNamedEnvAuth(t *testing.T) {
	const sentinel = "ctx-binary-prod-sentinel"
	prodState := newCLIFakeServer()
	prodGuard := newProjectContextGuard(prodState.handler(), true, "sandman", sentinel)
	prodTS := httptest.NewServer(prodGuard)
	defer prodTS.Close()

	dir := t.TempDir()
	projectPath := writeProjectAt(t, dir, cliProjectYAML("python train.py"))
	writeProjectContextsFile(t, dir, contextYAML(
		"127.0.0.1:1", contextServerAddr(prodTS),
		`    authUser: sandman
    authPasswordEnv: SANDMAN_PROD_PASSWORD
`))
	env := cleanSandmanEnv(
		"SANDMAN_ADDR=127.0.0.1:1",
		"SANDMAN_AUTH_USER=global-env-user",
		"SANDMAN_AUTH_PASSWORD=global-env-pass",
		"SANDMAN_AUTH_PASSWORD_FILE=",
		"SANDMAN_PROD_PASSWORD="+sentinel,
	)
	out, errOut, code := runSandmanBinary(t, env, "plan", projectPath, "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("plan --context prod exit=%d stderr=%s\nstdout:%s", code, errOut, out)
	}
	if prodGuard.requestCount() == 0 || prodGuard.unauthorizedCount() != 0 {
		t.Fatalf("prod requests=%d unauthorized=%d", prodGuard.requestCount(), prodGuard.unauthorizedCount())
	}
	user, pass, seen := prodGuard.creds()
	if !seen || user != "sandman" || pass != sentinel {
		t.Fatalf("prod auth = %q/%q seen=%v", user, pass, seen)
	}
	var pl project.Plan
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatalf("plan JSON: %v\n%s", err, out)
	}
	if pl.Context == nil || pl.Context.Name != "prod" || pl.Context.AuthSource != "env" || !pl.Context.AuthConfigured {
		t.Fatalf("plan context = %+v", pl.Context)
	}
	for _, leak := range []string{sentinel, "global-env-pass", "global-env-user", "SANDMAN_PROD_PASSWORD", "authUser"} {
		if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
			t.Fatalf("binary plan output leaked %q:\n%s\n%s", leak, out, errOut)
		}
	}

	// Missing named password env is validation_failed even though
	// SANDMAN_AUTH_PASSWORD is set; no daemon request is made.
	before := prodGuard.requestCount()
	env = cleanSandmanEnv(
		"SANDMAN_ADDR=127.0.0.1:1",
		"SANDMAN_AUTH_USER=global-env-user",
		"SANDMAN_AUTH_PASSWORD=global-env-pass",
		"SANDMAN_AUTH_PASSWORD_FILE=",
	)
	out, errOut, code = runSandmanBinary(t, env, "plan", projectPath, "--context", "prod", "--json")
	if code != 1 {
		t.Fatalf("missing env password exit=%d want 1\n%s\n%s", code, out, errOut)
	}
	envErr := assertEnvelope(t, "missing env password", errOut, ErrorCodeValidation, 1, 0)
	if !strings.Contains(envErr.Error.Message, "SANDMAN_PROD_PASSWORD") {
		t.Fatalf("missing env error should name variable: %s", envErr.Error.Message)
	}
	if strings.Contains(errOut, "global-env-pass") || strings.Contains(out, "global-env-pass") {
		t.Fatal("global auth env leaked")
	}
	if prodGuard.requestCount() != before {
		t.Fatalf("missing auth env contacted daemon")
	}
}

func cleanSandmanEnv(overrides ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "SANDMAN_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, overrides...)
}

func runSandmanBinary(t *testing.T, env []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Env = env
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("running %s: %v", binPath, err)
		}
	}
	return outB.String(), errB.String(), code
}
