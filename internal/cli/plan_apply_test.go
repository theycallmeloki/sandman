package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/project"
)

type cliFakePipe struct {
	Version int
	Spec    client.Pipeline
}

type cliFakeTxOp struct {
	Spec     client.Pipeline
	Update   bool
	Baseline int
}

type cliFakeServer struct {
	mu          sync.Mutex
	repos       map[string]bool
	pipelines   map[string]cliFakePipe
	secrets     map[string]bool
	txs         map[string][]cliFakeTxOp
	txSeq       int
	txsStarted  int
	txsFinished int
	mutations   int
	failFinish  bool
}

func newCLIFakeServer() *cliFakeServer {
	return &cliFakeServer{
		repos:     map[string]bool{},
		pipelines: map[string]cliFakePipe{},
		secrets:   map[string]bool{},
		txs:       map[string][]cliFakeTxOp{},
	}
}

func (s *cliFakeServer) err(w http.ResponseWriter, status int, msg string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *cliFakeServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/repos", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		names := make([]string, 0, len(s.repos))
		for n := range s.repos {
			names = append(names, n)
		}
		sort.Strings(names)
		out := make([]client.Repo, 0, len(names))
		for _, n := range names {
			out = append(out, client.Repo{Name: n})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.mutations++
		if s.repos[body.Name] {
			s.err(w, http.StatusBadRequest, fmt.Sprintf("repo %q already exists", body.Name))
			return
		}
		s.repos[body.Name] = true
		_ = json.NewEncoder(w).Encode(map[string]string{"name": body.Name})
	})
	mux.HandleFunc("DELETE /api/v1/repos/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		s.mu.Lock()
		defer s.mu.Unlock()
		s.mutations++
		if !s.repos[name] {
			s.err(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", name))
			return
		}
		delete(s.repos, name)
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	})
	mux.HandleFunc("GET /api/v1/secrets", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		names := make([]string, 0, len(s.secrets))
		for n := range s.secrets {
			names = append(names, n)
		}
		sort.Strings(names)
		out := make([]client.SecretInfo, 0, len(names))
		for _, n := range names {
			out = append(out, client.SecretInfo{Name: n, Type: "Opaque"})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /api/v1/pipelines", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		names := make([]string, 0, len(s.pipelines))
		for n := range s.pipelines {
			names = append(names, n)
		}
		sort.Strings(names)
		out := make([]client.PipelineInfo, 0, len(names))
		for _, n := range names {
			out = append(out, cliInfoFromSpec(s.pipelines[n].Spec, s.pipelines[n].Version))
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /api/v1/transactions", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.mutations++
		s.txsStarted++
		s.txSeq++
		id := fmt.Sprintf("tx-%d", s.txSeq)
		s.txs[id] = nil
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
	})
	mux.HandleFunc("POST /api/v1/pipelines", func(w http.ResponseWriter, r *http.Request) {
		tx := r.URL.Query().Get("transaction")
		if tx == "" {
			s.err(w, http.StatusBadRequest, "direct pipeline create disabled in test fake")
			return
		}
		var p client.Pipeline
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			s.err(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.mutations++
		if _, ok := s.txs[tx]; !ok {
			s.err(w, http.StatusNotFound, fmt.Sprintf("transaction %q not found", tx))
			return
		}
		if p.Transform != nil {
			for _, m := range p.Transform.Secrets {
				if !s.secrets[m.Name] {
					s.err(w, http.StatusNotFound, fmt.Sprintf("secret %q not found", m.Name))
					return
				}
			}
		}
		op := cliFakeTxOp{Spec: normalizeCLISpec(p), Update: p.Update}
		if p.Update {
			if cur, ok := s.pipelines[p.Name]; ok {
				op.Baseline = cur.Version
			}
		}
		s.txs[tx] = append(s.txs[tx], op)
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true", "transaction": tx})
	})
	mux.HandleFunc("POST /api/v1/transactions/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		s.mu.Lock()
		defer s.mu.Unlock()
		s.mutations++
		ops, ok := s.txs[id]
		if !ok {
			s.err(w, http.StatusNotFound, fmt.Sprintf("transaction %q not found", id))
			return
		}
		if s.failFinish {
			s.err(w, http.StatusBadRequest, "injected transaction failure")
			return
		}
		final := map[string]client.Pipeline{}
		for _, op := range ops {
			final[op.Spec.Name] = op.Spec
		}
		for _, op := range ops {
			if op.Update {
				cur, exists := s.pipelines[op.Spec.Name]
				if !exists {
					s.err(w, http.StatusNotFound, fmt.Sprintf("pipeline %q not found", op.Spec.Name))
					return
				}
				if cur.Version != op.Baseline {
					s.err(w, http.StatusBadRequest, fmt.Sprintf("pipeline %q was modified outside of transaction", op.Spec.Name))
					return
				}
			} else if _, exists := s.pipelines[op.Spec.Name]; exists {
				s.err(w, http.StatusBadRequest, fmt.Sprintf("pipeline %q already exists", op.Spec.Name))
				return
			}
			var repoErr string
			walkCLIInputs(op.Spec.Input, func(in *client.Input) {
				if repoErr != "" || in.Repo == "" || in.Cron != "" || in.Git != nil {
					return
				}
				if _, inTx := final[in.Repo]; inTx {
					return
				}
				if !s.repos[in.Repo] {
					repoErr = fmt.Sprintf("input repo %q not found", in.Repo)
				}
			})
			if repoErr != "" {
				s.err(w, http.StatusNotFound, repoErr)
				return
			}
		}
		for _, op := range ops {
			v := 1
			if op.Update {
				v = s.pipelines[op.Spec.Name].Version + 1
			}
			spec := op.Spec
			spec.Update = false
			s.pipelines[spec.Name] = cliFakePipe{Version: v, Spec: spec}
			s.repos[spec.Name] = true
		}
		delete(s.txs, id)
		s.txsFinished++
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "status": "finished"})
	})
	mux.HandleFunc("DELETE /api/v1/transactions/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		s.mu.Lock()
		defer s.mu.Unlock()
		s.mutations++
		if _, ok := s.txs[id]; !ok {
			s.err(w, http.StatusNotFound, fmt.Sprintf("transaction %q not found", id))
			return
		}
		delete(s.txs, id)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "status": "deleted"})
	})
	return mux
}

func normalizeCLISpec(p client.Pipeline) client.Pipeline {
	if p.Input != nil {
		materializeCLIInput(p.Input)
	}
	return p
}

func materializeCLIInput(in *client.Input) {
	if in == nil {
		return
	}
	if in.Name == "" {
		in.Name = strings.Map(func(r rune) rune {
			if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				return r
			}
			return '_'
		}, in.Repo)
	}
	if in.Branch == "" {
		in.Branch = "master"
	}
	for i := range in.Cross {
		materializeCLIInput(&in.Cross[i])
	}
	for i := range in.Join {
		materializeCLIInput(&in.Join[i])
	}
	for i := range in.Group {
		materializeCLIInput(&in.Group[i])
	}
	for i := range in.Union {
		materializeCLIInput(&in.Union[i])
	}
}

func walkCLIInputs(in *client.Input, visit func(*client.Input)) {
	if in == nil {
		return
	}
	for i := range in.Cross {
		walkCLIInputs(&in.Cross[i], visit)
	}
	for i := range in.Union {
		walkCLIInputs(&in.Union[i], visit)
	}
	for i := range in.Join {
		walkCLIInputs(&in.Join[i], visit)
	}
	for i := range in.Group {
		walkCLIInputs(&in.Group[i], visit)
	}
	visit(in)
}

func cliInfoFromSpec(spec client.Pipeline, version int) client.PipelineInfo {
	return client.PipelineInfo{
		Name:         spec.Name,
		Version:      version,
		Description:  spec.Description,
		Transform:    spec.Transform,
		Input:        spec.Input,
		Parallelism:  spec.Parallelism,
		ChunkSpec:    spec.ChunkSpec,
		MaxQueueSize: spec.MaxQueueSize,
		Autoscaling:  spec.Autoscaling,
		Standby:      spec.Standby,
		OutputBranch: spec.OutputBranch,
		Reprocess:    spec.Reprocess,
		EnableStats:  spec.EnableStats,
		Placement:    spec.Placement,
		Spout:        spec.Spout,
		Service:      spec.Service,
		Egress:       spec.Egress,
		Requires:     spec.Requires,
	}
}

func cliProjectYAML(cmd string) string {
	return `apiVersion: sandman/v1
kind: Project
name: ml-demo
repos:
  - name: raw-data
images:
  - name: trainer
    image: python:3.12-slim
inputs:
  - name: training_files
    repo: raw-data
    glob: "/*.csv"
resources:
  - name: gpu-train
    requests:
      cpu: 2
      memory: 4G
      gpu: 1
    limits:
      cpu: 4
      memory: 8G
secrets:
  - name: registry-token
pipelines:
  - name: train
    description: Train the model.
    image: trainer
    cmd: ["sh", "-c", "` + cmd + `"]
    input: training_files
    resources: gpu-train
    secrets:
      - name: registry-token
        key: token
        envVar: REGISTRY_TOKEN
        mountPath: /sandman/secrets
`
}

func writeCLIProject(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sandman.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCLIProjectCmd(t *testing.T, cmd *cobra.Command, args ...string) (string, string, error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errBuf.String(), err
}

func TestPlanApplyCLIEndToEnd(t *testing.T) {
	srvState := newCLIFakeServer()
	ts := httptest.NewServer(srvState.handler())
	defer ts.Close()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(ts.URL, "http://"))
	t.Cleanup(func() { SetAddr(oldAddr) })

	path := writeCLIProject(t, cliProjectYAML("python train.py"))

	// Plan create: human output names every category and leaves state
	// byte-for-byte unchanged.
	stateBefore, _ := json.Marshal(struct {
		Repos     map[string]bool
		Pipelines map[string]cliFakePipe
		Secrets   map[string]bool
		Tx        int
	}{srvState.repos, srvState.pipelines, srvState.secrets, srvState.txSeq})
	out, errOut, err := runCLIProjectCmd(t, newPlanCmd(), path)
	if err != nil {
		t.Fatalf("plan create: %v (stderr=%s)", err, errOut)
	}
	for _, want := range []string{
		"plan: ml-demo (",
		"new repos: raw-data",
		"create train (v1)",
		"missing secrets: registry-token",
		"resource requirements:",
		"gpu-train (pipelines: train)",
		"affected downstream pipelines: none",
		"likely reprocessing:",
		"train:",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("plan output missing %q:\n%s", want, out)
		}
	}
	stateAfter, _ := json.Marshal(struct {
		Repos     map[string]bool
		Pipelines map[string]cliFakePipe
		Secrets   map[string]bool
		Tx        int
	}{srvState.repos, srvState.pipelines, srvState.secrets, srvState.txSeq})
	if string(stateBefore) != string(stateAfter) || srvState.mutations != 0 {
		t.Fatalf("plan mutated server state: before=%s after=%s mutations=%d", stateBefore, stateAfter, srvState.mutations)
	}

	// Machine-readable plan shape.
	out, _, err = runCLIProjectCmd(t, newPlanCmd(), path, "--json")
	if err != nil {
		t.Fatalf("plan --json: %v", err)
	}
	var pl project.Plan
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatalf("plan --json output: %v\n%s", err, out)
	}
	if pl.Project != "ml-demo" || pl.NoChanges || len(pl.NewRepos) != 1 ||
		len(pl.MissingSecrets) != 1 || len(pl.Pipelines) != 1 || pl.Pipelines[0].Action != project.ActionCreate {
		t.Fatalf("plan JSON = %+v", pl)
	}

	// Missing secret blocks apply with actionable output and no mutation.
	_, _, err = runCLIProjectCmd(t, newApplyCmd(), path)
	if err == nil || !strings.Contains(err.Error(), "missing secrets: registry-token") || !strings.Contains(err.Error(), "sandman secret create") {
		t.Fatalf("apply missing secret error = %v", err)
	}
	if srvState.mutations != 0 || len(srvState.repos) != 0 || srvState.txsStarted != 0 {
		t.Fatalf("blocked apply mutated state: mutations=%d repos=%v txs=%d", srvState.mutations, srvState.repos, srvState.txsStarted)
	}

	// With the secret present, apply creates the declared repo and
	// pipeline in one transaction.
	srvState.mu.Lock()
	srvState.secrets["registry-token"] = true
	srvState.mu.Unlock()
	out, errOut, err = runCLIProjectCmd(t, newApplyCmd(), path)
	if err != nil {
		t.Fatalf("apply create: %v (stderr=%s)", err, errOut)
	}
	for _, want := range []string{"applied project ml-demo in transaction tx-1", "created repos: raw-data", "train (v1)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("apply output missing %q:\n%s", want, out)
		}
	}
	if !srvState.repos["raw-data"] || !srvState.repos["train"] || srvState.pipelines["train"].Version != 1 {
		t.Fatalf("state after apply: repos=%v pipelines=%v", srvState.repos, srvState.pipelines)
	}
	if srvState.txsStarted != 1 || srvState.txsFinished != 1 {
		t.Fatalf("transaction count started=%d finished=%d, want 1/1", srvState.txsStarted, srvState.txsFinished)
	}

	// Rerun is a no-op and opens no new transaction.
	mutsBefore := srvState.mutations
	out, _, err = runCLIProjectCmd(t, newApplyCmd(), path)
	if err != nil {
		t.Fatalf("apply rerun: %v", err)
	}
	if !strings.Contains(out, "no changes") {
		t.Fatalf("apply rerun output = %q, want no changes", out)
	}
	if srvState.mutations != mutsBefore || srvState.txsStarted != 1 {
		t.Fatalf("no-op apply mutated state: mutations %d -> %d, txs=%d", mutsBefore, srvState.mutations, srvState.txsStarted)
	}
	out, _, err = runCLIProjectCmd(t, newPlanCmd(), path)
	if err != nil {
		t.Fatalf("plan unchanged: %v", err)
	}
	if !strings.Contains(out, "no changes") || !strings.Contains(out, "noop train (v1)") {
		t.Fatalf("plan unchanged output:\n%s", out)
	}

	// Update is planned with versions and applied.
	updPath := writeCLIProject(t, cliProjectYAML("python train2.py"))
	out, _, err = runCLIProjectCmd(t, newPlanCmd(), updPath, "--json")
	if err != nil {
		t.Fatalf("plan update: %v", err)
	}
	if err := json.Unmarshal([]byte(out), &pl); err != nil {
		t.Fatal(err)
	}
	if pl.NoChanges || len(pl.Pipelines) != 1 || pl.Pipelines[0].Action != project.ActionUpdate ||
		pl.Pipelines[0].CurrentVersion != 1 || pl.Pipelines[0].Version != 2 {
		t.Fatalf("update plan = %+v", pl.Pipelines)
	}
	out, _, err = runCLIProjectCmd(t, newApplyCmd(), updPath)
	if err != nil {
		t.Fatalf("apply update: %v", err)
	}
	if !strings.Contains(out, "updated pipelines") || !strings.Contains(out, "train (v1 -> v2)") {
		t.Fatalf("apply update output:\n%s", out)
	}
	if srvState.pipelines["train"].Version != 2 || srvState.txsStarted != 2 {
		t.Fatalf("state after update: version=%d txs=%d", srvState.pipelines["train"].Version, srvState.txsStarted)
	}
}

func TestApplyCLIFailureRollsBackRepoAndTransaction(t *testing.T) {
	srvState := newCLIFakeServer()
	srvState.secrets["registry-token"] = true
	srvState.failFinish = true
	ts := httptest.NewServer(srvState.handler())
	defer ts.Close()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(ts.URL, "http://"))
	t.Cleanup(func() { SetAddr(oldAddr) })

	path := writeCLIProject(t, cliProjectYAML("python train.py"))
	_, _, err := runCLIProjectCmd(t, newApplyCmd(), path)
	if err == nil || !strings.Contains(err.Error(), "injected transaction failure") {
		t.Fatalf("apply failure = %v", err)
	}
	if srvState.repos["raw-data"] || len(srvState.repos) != 0 || len(srvState.pipelines) != 0 {
		t.Fatalf("partial state after failed apply: repos=%v pipelines=%v", srvState.repos, srvState.pipelines)
	}
	if len(srvState.txs) != 0 {
		t.Fatalf("transaction not aborted after failed apply: %v", srvState.txs)
	}
}
