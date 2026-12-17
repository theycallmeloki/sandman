package transactions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sandman/client"
)

// ---- test host ----

var errFakeNotFound = errors.New("not found")

type fakeNotFoundError struct{ msg string }

func (e *fakeNotFoundError) Error() string { return e.msg }
func (e *fakeNotFoundError) Unwrap() error { return errFakeNotFound }

type fakeLocks struct {
	finish sync.Mutex
	mu     sync.Mutex
	tx     map[string]*sync.Mutex
}

func (l *fakeLocks) LockFinish()   { l.finish.Lock() }
func (l *fakeLocks) UnlockFinish() { l.finish.Unlock() }
func (l *fakeLocks) LockTx(id string) {
	l.mu.Lock()
	if l.tx == nil {
		l.tx = map[string]*sync.Mutex{}
	}
	mu := l.tx[id]
	if mu == nil {
		mu = &sync.Mutex{}
		l.tx[id] = mu
	}
	l.mu.Unlock()
	mu.Lock()
}
func (l *fakeLocks) UnlockTx(id string) {
	l.mu.Lock()
	mu := l.tx[id]
	l.mu.Unlock()
	mu.Unlock()
}

type fakePipelineRec struct {
	Spec    client.Pipeline `json:"spec"`
	Version int             `json:"version"`
}

type fakeHost struct {
	dir   string
	locks fakeLocks

	idSeq atomic.Int64
	seq   atomic.Int64

	mu       sync.Mutex
	holds    map[string]bool
	cron     map[string]bool
	applied  []string
	coord    []string
	fault    func(string) error
	failOn   string
	resume   bool
	resumed  []string
	validate func(client.Pipeline, Scope) (client.Pipeline, error)
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	h := &fakeHost{
		dir:   t.TempDir(),
		holds: map[string]bool{},
		cron:  map[string]bool{},
	}
	for _, repo := range []string{"in", "in2"} {
		if err := os.MkdirAll(h.repoDir(repo), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h *fakeHost) StateDir() string { return h.dir }
func (h *fakeHost) Now() string      { return time.Now().UTC().Format(time.RFC3339Nano) }
func (h *fakeHost) NewID() string    { return fmt.Sprintf("tx-%d", h.idSeq.Add(1)) }
func (h *fakeHost) NotFound(format string, args ...any) error {
	return &fakeNotFoundError{msg: fmt.Sprintf(format, args...)}
}
func (h *fakeHost) Locks() Locks { return &h.locks }

func (h *fakeHost) ValidateAndPlan(spec client.Pipeline, scope Scope) (client.Pipeline, error) {
	if h.validate != nil {
		return h.validate(spec, scope)
	}
	if spec.Name == "" {
		return client.Pipeline{}, fmt.Errorf("pipeline must specify a name")
	}
	if spec.Transform == nil {
		return client.Pipeline{}, fmt.Errorf("pipeline must specify a transform")
	}
	if spec.Service != nil && scope.PortTaken != nil && scope.PortTaken(spec.Service.ExternalPort, spec.Name) {
		return client.Pipeline{}, fmt.Errorf("external port %d is already declared", spec.Service.ExternalPort)
	}
	if spec.Input != nil && spec.Input.Repo != "" && scope.RepoExists != nil && !scope.RepoExists(spec.Input.Repo) {
		return client.Pipeline{}, fmt.Errorf("input repo %q not found", spec.Input.Repo)
	}
	return spec, nil
}

func (h *fakeHost) pipelinePath(name string) string {
	return filepath.Join(h.dir, "pipelines", name+".json")
}
func (h *fakeHost) versionPath(name string, version int) string {
	return filepath.Join(h.dir, "pipelines", "versions", name, fmt.Sprintf("%d.json", version))
}
func (h *fakeHost) versionArchiveDir(name string) string {
	return filepath.Join(h.dir, "pipelines", "versions", name)
}
func (h *fakeHost) dedupPath(name string) string {
	return filepath.Join(h.dir, "dedup", name+".json")
}
func (h *fakeHost) repoDir(name string) string {
	return filepath.Join(h.dir, "repos", name)
}
func (h *fakeHost) commitPath(id string) string {
	return filepath.Join(h.dir, "spec-commits", id)
}

func (h *fakeHost) LoadPipeline(name string) (PipelineState, error) {
	b, err := os.ReadFile(h.pipelinePath(name))
	if err != nil {
		return PipelineState{}, err
	}
	var rec fakePipelineRec
	if err := json.Unmarshal(b, &rec); err != nil {
		return PipelineState{}, err
	}
	return PipelineState{Spec: rec.Spec, Version: rec.Version, Existing: &rec}, nil
}

func (h *fakeHost) ListPipelines() ([]client.PipelineInfo, error) {
	entries, err := os.ReadDir(filepath.Join(h.dir, "pipelines"))
	if err != nil {
		return nil, err
	}
	var out []client.PipelineInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		st, err := h.LoadPipeline(name)
		if err != nil {
			continue
		}
		out = append(out, client.PipelineInfo{Name: name, Service: st.Spec.Service})
	}
	return out, nil
}

func (h *fakeHost) PipelinePath(name string) string { return h.pipelinePath(name) }
func (h *fakeHost) VersionPath(name string, version int) string {
	return h.versionPath(name, version)
}
func (h *fakeHost) VersionArchiveDir(name string) string { return h.versionArchiveDir(name) }
func (h *fakeHost) DedupPath(name string) string         { return h.dedupPath(name) }

func (h *fakeHost) RepoExists(name string) bool {
	_, err := os.Stat(h.repoDir(name))
	return err == nil
}

func (h *fakeHost) CreateRepo(name string) error {
	if name == "" {
		return fmt.Errorf("invalid repo name %q", name)
	}
	if h.RepoExists(name) {
		return fmt.Errorf("repo %q already exists", name)
	}
	return os.MkdirAll(h.repoDir(name), 0o755)
}

func (h *fakeHost) DeleteRepoIfEmpty(name string) error {
	if name == "" || name == "spec" {
		return nil
	}
	if _, err := os.Stat(h.repoDir(name)); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return os.RemoveAll(h.repoDir(name))
}

func (h *fakeHost) DeleteCommit(ref string) error {
	if err := os.Remove(h.commitPath(ref)); err != nil {
		if os.IsNotExist(err) {
			return &fakeNotFoundError{msg: fmt.Sprintf("commit %q not found", ref)}
		}
		return err
	}
	return nil
}

func (h *fakeHost) IsNotFoundError(err error) bool { return errors.Is(err, errFakeNotFound) }

func (h *fakeHost) writePipelineFile(rec fakePipelineRec) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	for _, p := range []string{
		h.pipelinePath(rec.Spec.Name),
		h.versionPath(rec.Spec.Name, rec.Version),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, b, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, p); err != nil {
			return err
		}
	}
	return nil
}

func (h *fakeHost) startSpecCommit(scope Scope) error {
	id := fmt.Sprintf("spec-%d", h.seq.Add(1))
	if scope.SpecCommitStarted != nil {
		if err := scope.SpecCommitStarted(id); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(h.dir, "spec-commits"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(h.commitPath(id), []byte(id), 0o644); err != nil {
		return err
	}
	return nil
}

func (h *fakeHost) ApplyCreate(spec client.Pipeline, scope Scope) (ApplyResult, error) {
	h.mu.Lock()
	fail := h.failOn == spec.Name
	h.mu.Unlock()
	if fail {
		return ApplyResult{}, fmt.Errorf("injected apply failure for %s", spec.Name)
	}
	if err := h.startSpecCommit(scope); err != nil {
		return ApplyResult{}, err
	}
	if err := os.MkdirAll(h.repoDir(spec.Name), 0o755); err != nil {
		return ApplyResult{}, err
	}
	spec.Update = false
	rec := fakePipelineRec{Spec: spec, Version: 1}
	if err := h.writePipelineFile(rec); err != nil {
		return ApplyResult{}, err
	}
	h.mu.Lock()
	h.applied = append(h.applied, spec.Name)
	h.mu.Unlock()
	return ApplyResult{Version: 1}, nil
}

func (h *fakeHost) ApplyUpdate(existing any, spec client.Pipeline, scope Scope) (ApplyResult, error) {
	old, ok := existing.(*fakePipelineRec)
	if !ok || old == nil {
		return ApplyResult{}, fmt.Errorf("missing existing pipeline record")
	}
	h.mu.Lock()
	fail := h.failOn == spec.Name
	h.mu.Unlock()
	if fail {
		return ApplyResult{}, fmt.Errorf("injected apply failure for %s", spec.Name)
	}
	if err := h.startSpecCommit(scope); err != nil {
		return ApplyResult{}, err
	}
	if !reflect.DeepEqual(old.Spec.Input, spec.Input) {
		if err := os.Remove(h.dedupPath(spec.Name)); err != nil && !os.IsNotExist(err) {
			return ApplyResult{}, err
		}
	}
	spec.Update = false
	rec := fakePipelineRec{Spec: spec, Version: old.Version + 1}
	if err := h.writePipelineFile(rec); err != nil {
		return ApplyResult{}, err
	}
	h.mu.Lock()
	h.applied = append(h.applied, spec.Name)
	h.mu.Unlock()
	return ApplyResult{Version: rec.Version}, nil
}

func (h *fakeHost) CancelPipelineJobs(string) {}

func (h *fakeHost) CronTickerRunning(repo string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cron[repo]
}

func (h *fakeHost) StopCronTicker(repo string) {
	h.mu.Lock()
	delete(h.cron, repo)
	h.mu.Unlock()
}

func (h *fakeHost) Fault(step string) error {
	if h.fault == nil {
		return nil
	}
	return h.fault(step)
}

func (h *fakeHost) Hold(names []string) {
	h.mu.Lock()
	for _, name := range names {
		h.holds[name] = true
	}
	h.mu.Unlock()
}

func (h *fakeHost) ReleaseHolds(names []string) {
	h.mu.Lock()
	for _, name := range names {
		delete(h.holds, name)
	}
	h.mu.Unlock()
}

func (h *fakeHost) RunAsync(fn func()) { fn() }

func (h *fakeHost) CoordinatePipelines(_ map[string]client.Pipeline, _ map[string][]string, order []string) {
	h.mu.Lock()
	h.coord = append(h.coord, order...)
	h.mu.Unlock()
}

func (h *fakeHost) ResumeTransactionOperation(id string) bool {
	h.mu.Lock()
	h.resumed = append(h.resumed, id)
	resume := h.resume
	h.mu.Unlock()
	return resume
}

// helpers

func specFor(name string) client.Pipeline {
	return client.Pipeline{
		Name:      name,
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"true"}},
		Input:     &client.Input{Name: "in", Repo: "in", Glob: "/*"},
	}
}

func writeRawOp(t *testing.T, h *fakeHost, id string, seq int, op Op) {
	t.Helper()
	dir := Dir(h.dir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%06d.json", seq)), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func startTx(t *testing.T, m *Manager) string {
	t.Helper()
	id, err := m.Start()
	if err != nil {
		t.Fatalf("start transaction: %v", err)
	}
	return id
}

// ---- staging, concurrent staging, lifecycle races ----

func TestConcurrentStaging100UniqueDurableOps(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := startTx(t, m)
	const n = 100
	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = m.Stage(id, specFor(fmt.Sprintf("stage-%03d", i)))
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("stage %d: %v", i, err)
		}
	}
	ops, err := m.LoadOps(id)
	if err != nil {
		t.Fatalf("load ops: %v", err)
	}
	if len(ops) != n {
		t.Fatalf("durable ops = %d, want %d", len(ops), n)
	}
	seen := map[string]bool{}
	for _, op := range ops {
		if seen[op.Spec.Name] {
			t.Fatalf("duplicate staged pipeline %q", op.Spec.Name)
		}
		seen[op.Spec.Name] = true
	}
	entries, err := os.ReadDir(Dir(h.dir, id))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		if _, ok := OpNumber(e.Name()); ok {
			files = append(files, e.Name())
		}
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("left temp file %q", e.Name())
		}
	}
	if len(files) != n {
		t.Fatalf("operation files = %d, want %d", len(files), n)
	}
	for i := range n {
		want := fmt.Sprintf("%06d.json", i)
		found := false
		for _, f := range files {
			if f == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing sequence file %q", want)
		}
	}
}

func TestFinishRacingStagingLinearizable(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	const iterations = 10
	const n = 32
	for iter := 0; iter < iterations; iter++ {
		id := startTx(t, m)
		seed := fmt.Sprintf("seed-%d", iter)
		if err := m.Stage(id, specFor(seed)); err != nil {
			t.Fatalf("iteration %d seed: %v", iter, err)
		}
		start := make(chan struct{})
		errs := make([]error, n)
		var finishErr error
		var wg sync.WaitGroup
		wg.Add(n + 1)
		for i := range n {
			go func(i int) {
				defer wg.Done()
				<-start
				errs[i] = m.Stage(id, specFor(fmt.Sprintf("finish-race-%d-%02d", iter, i)))
			}(i)
		}
		go func() {
			defer wg.Done()
			<-start
			finishErr = m.Finish(id)
		}()
		close(start)
		wg.Wait()
		if finishErr != nil {
			t.Fatalf("iteration %d finish: %v", iter, finishErr)
		}
		for i, err := range errs {
			name := fmt.Sprintf("finish-race-%d-%02d", iter, i)
			_, loadErr := m.host.LoadPipeline(name)
			if err == nil {
				if loadErr != nil {
					t.Fatalf("iteration %d accepted stage %q not applied: %v", iter, name, loadErr)
				}
			} else {
				if !strings.Contains(err.Error(), "not found") {
					t.Fatalf("iteration %d stage %q failed unexpectedly: %v", iter, name, err)
				}
				if loadErr == nil {
					t.Fatalf("iteration %d rejected stage %q applied anyway", iter, name)
				}
			}
		}
		if _, err := m.host.LoadPipeline(seed); err != nil {
			t.Fatalf("iteration %d seed missing: %v", iter, err)
		}
		if err := m.Stage(id, specFor(fmt.Sprintf("after-finish-%d", iter))); err == nil {
			t.Fatalf("iteration %d staged after finish", iter)
		}
	}
}

func TestAbortRacingStagingLinearizable(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	const iterations = 10
	const n = 32
	for iter := 0; iter < iterations; iter++ {
		id := startTx(t, m)
		if err := m.Stage(id, specFor(fmt.Sprintf("abort-seed-%d", iter))); err != nil {
			t.Fatalf("iteration %d seed: %v", iter, err)
		}
		start := make(chan struct{})
		errs := make([]error, n)
		var deleteErr error
		var wg sync.WaitGroup
		wg.Add(n + 1)
		for i := range n {
			go func(i int) {
				defer wg.Done()
				<-start
				errs[i] = m.Stage(id, specFor(fmt.Sprintf("abort-race-%d-%02d", iter, i)))
			}(i)
		}
		go func() {
			defer wg.Done()
			<-start
			deleteErr = m.Delete(id)
		}()
		close(start)
		wg.Wait()
		if deleteErr != nil {
			t.Fatalf("iteration %d abort: %v", iter, deleteErr)
		}
		if err := m.Exists(id); err == nil {
			t.Fatalf("iteration %d transaction dir survived abort", iter)
		}
		for i, err := range errs {
			if err == nil {
				continue
			}
			if !strings.Contains(err.Error(), "not found") {
				t.Fatalf("iteration %d stage %d failed unexpectedly: %v", iter, i, err)
			}
		}
		post := fmt.Sprintf("after-abort-%d", iter)
		if err := m.Stage(id, specFor(post)); err == nil {
			t.Fatalf("iteration %d staged after abort", iter)
		}
		if _, err := m.host.LoadPipeline(post); err == nil {
			t.Fatalf("iteration %d aborted pipeline persisted", iter)
		}
		if tmp, _ := filepath.Glob(filepath.Join(Dir(h.dir, id), "*.tmp")); len(tmp) != 0 {
			t.Fatalf("iteration %d left temp files: %v", iter, tmp)
		}
	}
}

// ---- validation ----

func TestValidationOrchestration(t *testing.T) {
	t.Run("empty finish", func(t *testing.T) {
		h := newFakeHost(t)
		m := New(h)
		id := startTx(t, m)
		if err := m.Finish(id); err == nil || !strings.Contains(err.Error(), "has no operations") {
			t.Fatalf("finish empty = %v", err)
		}
	})
	t.Run("duplicate create and unknown op", func(t *testing.T) {
		h := newFakeHost(t)
		m := New(h)
		id := startTx(t, m)
		writeRawOp(t, h, id, 0, Op{Kind: KindCreate, Spec: specFor("dup")})
		writeRawOp(t, h, id, 1, Op{Kind: KindCreate, Spec: specFor("dup")})
		if err := m.Finish(id); err == nil || !strings.Contains(err.Error(), "specified more than once") {
			t.Fatalf("duplicate finish = %v", err)
		}
		raw := startTx(t, m)
		writeRawOp(t, h, raw, 0, Op{Kind: "bogus", Spec: specFor("x")})
		if err := m.Finish(raw); err == nil || !strings.Contains(err.Error(), "unknown operation") {
			t.Fatalf("unknown finish = %v", err)
		}
	})
	t.Run("modified outside transaction", func(t *testing.T) {
		h := newFakeHost(t)
		m := New(h)
		if _, err := h.ApplyCreate(specFor("p"), Scope{}); err != nil {
			t.Fatal(err)
		}
		id := startTx(t, m)
		upd := specFor("p")
		upd.Update = true
		upd.Description = "v2"
		if err := m.Stage(id, upd); err != nil {
			t.Fatal(err)
		}
		// Modify outside the transaction after staging.
		outside := specFor("p")
		outside.Description = "outside"
		if _, err := h.ApplyUpdate(func() any {
			st, _ := h.LoadPipeline("p")
			return st.Existing
		}(), outside, Scope{}); err != nil {
			t.Fatal(err)
		}
		if err := m.Finish(id); err == nil || !strings.Contains(err.Error(), "modified outside of transaction") {
			t.Fatalf("finish = %v", err)
		}
	})
	t.Run("update missing and incomplete", func(t *testing.T) {
		h := newFakeHost(t)
		m := New(h)
		id := startTx(t, m)
		writeRawOp(t, h, id, 0, Op{Kind: KindUpdate, Spec: func() client.Pipeline {
			p := specFor("missing")
			p.Update = true
			return p
		}(), Baseline: 1})
		if err := m.Finish(id); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("missing update finish = %v", err)
		}
		raw := startTx(t, m)
		if err := os.MkdirAll(filepath.Dir(h.PipelinePath("bad")), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.PipelinePath("bad"), []byte("{corrupt"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeRawOp(t, h, raw, 0, Op{Kind: KindUpdate, Spec: func() client.Pipeline {
			p := specFor("bad")
			p.Update = true
			return p
		}(), Baseline: 1})
		if err := m.Finish(raw); err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Fatalf("incomplete update finish = %v", err)
		}
	})
	t.Run("create already exists", func(t *testing.T) {
		h := newFakeHost(t)
		m := New(h)
		if _, err := h.ApplyCreate(specFor("exists"), Scope{}); err != nil {
			t.Fatal(err)
		}
		id := startTx(t, m)
		writeRawOp(t, h, id, 0, Op{Kind: KindCreate, Spec: specFor("exists")})
		if err := m.Finish(id); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("finish = %v", err)
		}
	})
	t.Run("dependency cycle", func(t *testing.T) {
		h := newFakeHost(t)
		m := New(h)
		id := startTx(t, m)
		a := specFor("a")
		a.Input = &client.Input{Name: "in", Repo: "b", Glob: "/*"}
		b := specFor("b")
		b.Input = &client.Input{Name: "in", Repo: "a", Glob: "/*"}
		writeRawOp(t, h, id, 0, Op{Kind: KindCreate, Spec: a})
		writeRawOp(t, h, id, 1, Op{Kind: KindCreate, Spec: b})
		if err := m.Finish(id); err == nil || !strings.Contains(err.Error(), "dependency cycle") {
			t.Fatalf("finish = %v", err)
		}
	})
	t.Run("stage deferred repo and port conflict", func(t *testing.T) {
		h := newFakeHost(t)
		m := New(h)
		id := startTx(t, m)
		missing := specFor("uses-missing")
		missing.Input = &client.Input{Name: "in", Repo: "not-there", Glob: "/*"}
		if err := m.Stage(id, missing); err != nil {
			t.Fatalf("stage must defer repo existence: %v", err)
		}
		first := specFor("svc-one")
		first.Service = &client.Service{InternalPort: 19001, ExternalPort: 19002}
		if err := m.Stage(id, first); err != nil {
			t.Fatalf("stage first service: %v", err)
		}
		second := specFor("svc-two")
		second.Service = &client.Service{InternalPort: 19003, ExternalPort: 19002}
		if err := m.Stage(id, second); err == nil || !strings.Contains(err.Error(), "already declared") {
			t.Fatalf("stage conflicting service = %v", err)
		}
		if err := m.Finish(id); err == nil || !strings.Contains(err.Error(), "input repo") {
			t.Fatalf("finish missing repo = %v", err)
		}
	})
	t.Run("stage rejects malformed", func(t *testing.T) {
		h := newFakeHost(t)
		m := New(h)
		id := startTx(t, m)
		if err := m.Stage(id, client.Pipeline{Name: "bad"}); err == nil || !strings.Contains(err.Error(), "transform") {
			t.Fatalf("stage missing transform = %v", err)
		}
	})
}

// ---- finish journal, rollback, abort ----

func TestFinishRollbackRestoresPriorState(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	if _, err := h.ApplyCreate(specFor("existing"), Scope{}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(h.DedupPath("existing")), 0o755); err != nil {
		t.Fatal(err)
	}
	dedupBefore := []byte(`{"d1":{"hash":"h","outcome":"success"}}`)
	if err := os.WriteFile(h.DedupPath("existing"), dedupBefore, 0o644); err != nil {
		t.Fatal(err)
	}
	beforeSpec, _ := os.ReadDir(filepath.Join(h.dir, "spec-commits"))
	beforeCount := len(beforeSpec)

	id := startTx(t, m)
	if err := m.Stage(id, specFor("created")); err != nil {
		t.Fatal(err)
	}
	upd := specFor("existing")
	upd.Update = true
	upd.Input = &client.Input{Name: "in", Repo: "in2", Glob: "/*"}
	if err := m.Stage(id, upd); err != nil {
		t.Fatal(err)
	}
	// The third operation applies first two, then fails in apply and forces
	// a rollback of everything.
	h.mu.Lock()
	h.failOn = "fail-me"
	h.mu.Unlock()
	if err := m.Stage(id, specFor("fail-me")); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish(id); err == nil || !strings.Contains(err.Error(), "injected apply failure") {
		t.Fatalf("finish = %v", err)
	}
	if _, err := h.LoadPipeline("created"); err == nil {
		t.Fatal("rolled-back pipeline record survived")
	}
	if h.RepoExists("created") {
		t.Fatal("rolled-back output repo survived")
	}
	if _, err := os.Stat(h.VersionArchiveDir("created")); err == nil {
		t.Fatal("rolled-back version archive survived")
	}
	st, err := h.LoadPipeline("existing")
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != 1 || st.Spec.Input == nil || st.Spec.Input.Repo != "in" {
		t.Fatalf("restored pipeline = version %d spec input %+v", st.Version, st.Spec.Input)
	}
	if _, err := os.Stat(h.VersionPath("existing", 2)); err == nil {
		t.Fatal("rolled-back version 2 archive survived")
	}
	gotDedup, err := os.ReadFile(h.DedupPath("existing"))
	if err != nil {
		t.Fatalf("dedup after rollback: %v", err)
	}
	if string(gotDedup) != string(dedupBefore) {
		t.Fatalf("dedup = %q, want %q", gotDedup, dedupBefore)
	}
	afterSpec, _ := os.ReadDir(filepath.Join(h.dir, "spec-commits"))
	if len(afterSpec) != beforeCount {
		t.Fatalf("spec commits = %d, want %d", len(afterSpec), beforeCount)
	}
	if _, err := os.Stat(JournalPath(h.dir, id)); err == nil {
		t.Fatal("rolled-back journal still exists")
	}
	if err := m.Exists(id); err != nil {
		t.Fatalf("staged transaction removed: %v", err)
	}
}

func TestDeleteRollsBackJournalFirst(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := startTx(t, m)
	writeRawOp(t, h, id, 0, Op{Kind: KindCreate, Spec: specFor("residue")})
	if err := os.MkdirAll(h.repoDir("residue"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Simulate an applied residue with a durable finish journal.
	if err := h.writePipelineFile(fakePipelineRec{Spec: specFor("residue"), Version: 1}); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteJournal(id, &Journal{Started: h.Now(), Ops: []*JournalOp{{
		Kind: KindCreate, Name: "residue", Version: 1, Applied: true,
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(id); err != nil {
		t.Fatalf("abort with journal: %v", err)
	}
	if _, err := h.LoadPipeline("residue"); err == nil {
		t.Fatal("abort stranded rolled-back pipeline")
	}
	if h.RepoExists("residue") {
		t.Fatal("abort stranded rolled-back repo")
	}
	if _, err := os.Stat(Dir(h.dir, id)); !os.IsNotExist(err) {
		t.Fatalf("transaction dir survived abort: %v", err)
	}
}

func TestPrepareAndRollbackJournalIdempotent(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	if _, err := h.ApplyCreate(specFor("p"), Scope{}); err != nil {
		t.Fatal(err)
	}
	id := startTx(t, m)
	updateOp := &Op{Kind: KindUpdate, Spec: func() client.Pipeline {
		p := specFor("p")
		p.Update = true
		return p
	}()}
	entry, existing, err := m.PrepareJournalOp(id, 0, updateOp)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Baseline != 1 || entry.Version != 2 || entry.PrevRecord == "" || existing == nil {
		t.Fatalf("journal entry = %+v", entry)
	}
	if _, err := os.Stat(filepath.Join(Dir(h.dir, id), entry.PrevRecord)); err != nil {
		t.Fatalf("record backup missing: %v", err)
	}
	// Simulate update side effects: remove old version? create v2 archive/file.
	if _, err := h.ApplyUpdate(existing, updateOp.Spec, Scope{}); err != nil {
		t.Fatal(err)
	}
	j := &Journal{Started: h.Now(), Ops: []*JournalOp{entry}}
	if err := m.RollbackJournal(id, j); err != nil {
		t.Fatalf("first rollback: %v", err)
	}
	if err := m.RollbackJournal(id, j); err != nil {
		t.Fatalf("second rollback: %v", err)
	}
	st, err := h.LoadPipeline("p")
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != 1 {
		t.Fatalf("restored version = %d, want 1", st.Version)
	}
	if _, err := os.Stat(h.VersionPath("p", 2)); err == nil {
		t.Fatal("introduced version archive survived rollback")
	}
}

// ---- operation journal transitions ----

func TestOperationJournalTransitions(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := "tx-op"
	final := map[string]client.Pipeline{"b": specFor("b"), "a": specFor("a")}
	deps := map[string][]string{"b": {"a"}}
	order := []string{"a", "b"}
	if err := m.BeginOperation(id, final, deps, order); err != nil {
		t.Fatal(err)
	}
	rec, err := m.LoadOperation(id)
	if err != nil || rec == nil {
		t.Fatalf("load operation = %+v (err %v)", rec, err)
	}
	if rec.Kind != "transaction" || rec.State != "open" || !reflect.DeepEqual(rec.Pipelines, []string{"a", "b"}) {
		t.Fatalf("begin record = %+v", rec)
	}
	if len(rec.Steps) != 1 || rec.Steps[0] != "opened" || rec.CreatedAt == "" || rec.UpdatedAt == "" {
		t.Fatalf("begin steps/timestamps = %+v", rec)
	}
	if err := m.MarkOperationApplied(id); err != nil {
		t.Fatal(err)
	}
	rec, _ = m.LoadOperation(id)
	if rec.State != "applied" || !contains(rec.Steps, "applied") {
		t.Fatalf("applied record = %+v", rec)
	}
	m.MarkOperationCoordinated(id)
	rec, _ = m.LoadOperation(id)
	if !contains(rec.Steps, "coordinated") {
		t.Fatalf("coordinated record = %+v", rec)
	}
	m.MarkOperationCoordinated(id) // idempotent step
	rec, _ = m.LoadOperation(id)
	count := 0
	for _, s := range rec.Steps {
		if s == "coordinated" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("coordinated step duplicated: %+v", rec.Steps)
	}
	m.CompleteOperation(id)
	if rec, err := m.LoadOperation(id); err != nil || rec != nil {
		t.Fatalf("record after complete = %+v (err %v)", rec, err)
	}
	if err := m.MarkOperationApplied(id); err == nil || !strings.Contains(err.Error(), "disappeared") {
		t.Fatalf("mark applied missing = %v", err)
	}
	if err := m.MarkOperationApplied("other"); err == nil {
		t.Fatal("mark applied missing other returned nil")
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestJournalCorruptionAndRemoval(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := startTx(t, m)
	if err := os.WriteFile(JournalPath(h.dir, id), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LoadJournal(id); err == nil || !strings.Contains(err.Error(), "corrupted journal") {
		t.Fatalf("corrupt journal load = %v", err)
	}
	if err := m.RemoveJournal(id); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveJournal(id); err != nil {
		t.Fatalf("idempotent remove: %v", err)
	}
	opID := "tx-bad-op"
	if err := os.MkdirAll(filepath.Dir(m.OperationJournalPath(opID)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.OperationJournalPath(opID), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LoadOperation(opID); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("corrupt operation load = %v", err)
	}
}

// ---- crash / recovery behavior ----

func TestCrashRecoveryBoundaries(t *testing.T) {
	steps := []string{FaultAfterJournal, FaultAfterApply, FaultAfterMark}
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			h := newFakeHost(t)
			m := New(h)
			id := startTx(t, m)
			if err := m.Stage(id, specFor("crashy")); err != nil {
				t.Fatal(err)
			}
			h.fault = func(s string) error {
				if s == step {
					return errors.New("injected crash")
				}
				return nil
			}
			if err := m.Finish(id); err == nil {
				t.Fatalf("finish crossed crash boundary %s", step)
			}
			if _, err := os.Stat(JournalPath(h.dir, id)); err != nil {
				t.Fatalf("journal missing after crash at %s: %v", step, err)
			}
			if step == FaultAfterJournal {
				if _, err := h.LoadPipeline("crashy"); err == nil {
					t.Fatal("pipeline applied before journal boundary")
				}
			} else if _, err := h.LoadPipeline("crashy"); err != nil {
				t.Fatalf("pipeline residue missing at %s: %v", step, err)
			}
			if err := m.Exists(id); err != nil {
				t.Fatalf("staged transaction lost at %s: %v", step, err)
			}

			// Restart-style reconciliation over the same state.
			h.fault = nil
			m2 := New(h)
			m2.Reconcile()
			if _, err := os.Stat(JournalPath(h.dir, id)); err == nil {
				t.Fatalf("recovery left journal behind at %s", step)
			}
			if _, err := h.LoadPipeline("crashy"); err == nil {
				t.Fatalf("recovery left pipeline at %s", step)
			}
			if h.RepoExists("crashy") {
				t.Fatalf("recovery left repo at %s", step)
			}
			if _, err := os.Stat(m.OperationJournalPath(id)); !os.IsNotExist(err) {
				t.Fatalf("recovery left operation record at %s: %v", step, err)
			}
			if err := m2.Exists(id); err != nil {
				t.Fatalf("recovery removed staged transaction at %s: %v", step, err)
			}
			if err := m2.Finish(id); err != nil {
				t.Fatalf("retry finish after recovery at %s: %v", step, err)
			}
			st, err := h.LoadPipeline("crashy")
			if err != nil || st.Version != 1 {
				t.Fatalf("pipeline after retry = %+v (err %v)", st, err)
			}
		})
	}
}

func TestCrashAfterArtifactsResume(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := startTx(t, m)
	if err := m.Stage(id, specFor("done")); err != nil {
		t.Fatal(err)
	}
	h.fault = func(s string) error {
		if s == FaultAfterArtifacts {
			return errors.New("injected crash")
		}
		return nil
	}
	if err := m.Finish(id); err == nil {
		t.Fatal("finish crossed after-artifacts boundary")
	}
	h.fault = nil
	if _, err := os.Stat(Dir(h.dir, id)); err == nil {
		t.Fatal("transaction dir survived artifact boundary")
	}
	rec, err := m.LoadOperation(id)
	if err != nil || rec == nil || rec.State != "applied" {
		t.Fatalf("operation record = %+v (err %v), want applied", rec, err)
	}
	h.resume = true
	if err := New(h).Finish(id); err != nil {
		t.Fatalf("retried finish resume: %v", err)
	}
	if len(h.resumed) != 1 || h.resumed[0] != id {
		t.Fatalf("resumed = %v, want [%s]", h.resumed, id)
	}
	if _, err := h.LoadPipeline("done"); err != nil {
		t.Fatalf("applied pipeline disappeared: %v", err)
	}
}

func TestCrashAfterCoordinateKeepsAppliedRecord(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := startTx(t, m)
	if err := m.Stage(id, specFor("coord")); err != nil {
		t.Fatal(err)
	}
	h.fault = func(s string) error {
		if s == FaultAfterCoordinate {
			return errors.New("injected crash")
		}
		return nil
	}
	if err := m.Finish(id); err != nil {
		t.Fatalf("finish before coordinate seam: %v", err)
	}
	rec, err := m.LoadOperation(id)
	if err != nil || rec == nil || rec.State != "applied" {
		t.Fatalf("operation record after coordinator crash = %+v (err %v)", rec, err)
	}
	if contains(rec.Steps, "coordinated") {
		t.Fatalf("coordinated step recorded across crash: %+v", rec)
	}
	if len(h.coord) != 1 || h.coord[0] != "coord" {
		t.Fatalf("coordinated order = %v", h.coord)
	}
}

func TestReconcileLeavesUnreadableJournalForRetry(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := startTx(t, m)
	if err := os.WriteFile(JournalPath(h.dir, id), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.Reconcile()
	if _, err := os.Stat(JournalPath(h.dir, id)); err != nil {
		t.Fatalf("reconcile removed unreadable journal: %v", err)
	}
	if err := m.Exists(id); err != nil {
		t.Fatalf("reconcile lost transaction: %v", err)
	}
}

func TestRollbackReportsRestoreFailure(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := startTx(t, m)
	j := &Journal{Started: h.Now(), Ops: []*JournalOp{{
		Kind: KindUpdate, Name: "missing-baseline", Baseline: 1, Version: 2,
	}}}
	err := m.RollbackJournal(id, j)
	if err == nil || !strings.Contains(err.Error(), "missing-baseline") {
		t.Fatalf("rollback = %v", err)
	}
}

// ---- journal metadata and topo order ----

func TestJournalWriteRoundTripAndNaming(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	id := startTx(t, m)
	j := &Journal{Started: h.Now(), Ops: []*JournalOp{{Kind: KindCreate, Name: "p", Version: 1, Applied: true}}}
	if err := m.WriteJournal(id, j); err != nil {
		t.Fatal(err)
	}
	got, err := m.LoadJournal(id)
	if err != nil || !reflect.DeepEqual(got, j) {
		t.Fatalf("round trip = %+v (err %v), want %+v", got, err, j)
	}
	if JournalPath(h.dir, id) != filepath.Join(h.dir, "transactions", id, "journal.json") {
		t.Fatalf("journal path = %q", JournalPath(h.dir, id))
	}
	if _, ok := OpNumber("journal.json"); ok {
		t.Fatal("journal.json decoded as an operation")
	}
	if _, ok := OpNumber("op-000000-record.json"); ok {
		t.Fatal("rollback backup decoded as an operation")
	}
	if n, ok := OpNumber("000012.json"); !ok || n != 12 {
		t.Fatalf("OpNumber(000012.json) = %d,%t", n, ok)
	}
	if _, ok := OpNumber("0000a2.json"); ok {
		t.Fatal("non-numeric op decoded")
	}
}

func TestTopoOrderDependencyAndCycle(t *testing.T) {
	final := map[string]client.Pipeline{
		"a": specFor("a"),
		"b": specFor("b"),
		"c": specFor("c"),
	}
	deps := map[string][]string{"b": {"a"}, "c": {"b"}}
	order, err := TopoOrder(final, deps)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []string{"a", "b", "c"}) {
		t.Fatalf("order = %v", order)
	}
	cycle := map[string][]string{"a": {"b"}, "b": {"a"}}
	if _, err := TopoOrder(final, cycle); err == nil {
		t.Fatal("cycle accepted")
	}
}

func TestSideReposAndCronTickers(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	h.mu.Lock()
	h.cron["p-tick"] = true
	h.mu.Unlock()
	spec := client.Pipeline{
		Name: "p",
		Input: &client.Input{Cross: []client.Input{
			{Name: "tick", Cron: "@every 1h"},
			{Name: "git", Git: &client.GitInput{URL: "https://example.com/org/repo.git"}},
			{Name: "existing", Repo: "existing"},
		}},
	}
	if err := os.MkdirAll(h.repoDir("existing"), 0o755); err != nil {
		t.Fatal(err)
	}
	repos := m.NewSideRepos(spec)
	sort.Strings(repos)
	if !reflect.DeepEqual(repos, []string{"git", "p-tick"}) {
		t.Fatalf("side repos = %v", repos)
	}
	if tickers := m.NewCronTickers(spec); len(tickers) != 0 {
		t.Fatalf("running ticker reported as new: %v", tickers)
	}
	h.mu.Lock()
	delete(h.cron, "p-tick")
	h.mu.Unlock()
	if tickers := m.NewCronTickers(spec); !reflect.DeepEqual(tickers, []string{"p-tick"}) {
		t.Fatalf("new tickers = %v", tickers)
	}
}

func TestDeploymentOutcomePersistsAndIdempotent(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	req := DeploymentRequest{
		IdempotencyKey: "deploy-key-1",
		RequestHash:    "request-hash-1",
		Project:        "ml-demo",
		Repos:          []string{"raw"},
	}
	out, created, err := m.StartWithRequest(req)
	if err != nil {
		t.Fatalf("StartWithRequest: %v", err)
	}
	if !created || out.Status != OutcomeStatusOpen || out.ID == "" {
		t.Fatalf("start outcome = %+v created=%t", out, created)
	}
	id := out.ID
	spec := specFor("train")
	spec.Input = &client.Input{Name: "raw", Repo: "raw", Glob: "/*"}
	if err := m.Stage(id, spec); err != nil {
		t.Fatalf("stage: %v", err)
	}
	fin, err := m.FinishOutcome(id)
	if err != nil {
		t.Fatalf("FinishOutcome: %v", err)
	}
	if fin.Status != OutcomeStatusFinished || fin.ID != id || fin.IdempotencyKey != req.IdempotencyKey {
		t.Fatalf("finished outcome = %+v", fin)
	}
	if !reflect.DeepEqual(fin.CreatedRepos, []string{"raw"}) {
		t.Fatalf("created repos = %v, want [raw]", fin.CreatedRepos)
	}
	if len(fin.Ops) != 1 || fin.Ops[0].Kind != KindCreate || fin.Ops[0].Pipeline != "train" || fin.Ops[0].Version != 1 {
		t.Fatalf("outcome ops = %+v", fin.Ops)
	}
	if !h.RepoExists("raw") || !h.RepoExists("train") {
		t.Fatalf("repos after finish = raw:%t train:%t", h.RepoExists("raw"), h.RepoExists("train"))
	}
	if err := m.Exists(id); err == nil {
		t.Fatal("finished transaction directory still exists")
	}
	// The outcome remains readable after the transaction leaves the open list,
	// both by transaction id and by idempotency key.
	loaded, err := m.LoadOutcome(id)
	if err != nil || loaded == nil || loaded.Status != OutcomeStatusFinished {
		t.Fatalf("LoadOutcome = %+v (err %v)", loaded, err)
	}
	byKey, err := m.FindOutcomeByKey(req.IdempotencyKey)
	if err != nil || byKey == nil || byKey.ID != id {
		t.Fatalf("FindOutcomeByKey = %+v (err %v)", byKey, err)
	}
	// Duplicate start and finish return the same identity/outcome.
	dup, created, err := m.StartWithRequest(req)
	if err != nil {
		t.Fatalf("duplicate StartWithRequest: %v", err)
	}
	if created || !dup.Idempotent || dup.ID != id || dup.Status != OutcomeStatusFinished {
		t.Fatalf("duplicate start outcome = %+v created=%t", dup, created)
	}
	again, err := m.FinishOutcome(id)
	if err != nil {
		t.Fatalf("duplicate FinishOutcome: %v", err)
	}
	if !again.Idempotent || again.ID != id || again.Status != OutcomeStatusFinished {
		t.Fatalf("duplicate finish outcome = %+v", again)
	}
	if len(h.applied) != 1 {
		t.Fatalf("duplicate finish reapplied: %v", h.applied)
	}
	// Reusing the key for a different request is refused.
	other := req
	other.RequestHash = "different-hash"
	if _, _, err := m.StartWithRequest(other); err == nil {
		t.Fatal("idempotency key reused for a different request must be refused")
	}
	// Non-keyed transactions also keep a durable finished outcome.
	plain := startTx(t, m)
	if err := m.Stage(plain, specFor("plain")); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish(plain); err != nil {
		t.Fatalf("finish plain: %v", err)
	}
	plainOut, err := m.LoadOutcome(plain)
	if err != nil || plainOut == nil || plainOut.Status != OutcomeStatusFinished {
		t.Fatalf("plain outcome = %+v (err %v)", plainOut, err)
	}
}

func TestDeploymentRepoRollbackRejectAndCrashRecovery(t *testing.T) {
	h := newFakeHost(t)
	m := New(h)
	req := DeploymentRequest{
		IdempotencyKey: "deploy-reject",
		RequestHash:    "hash-reject",
		Project:        "ml-demo",
		Repos:          []string{"raw"},
	}
	out, _, err := m.StartWithRequest(req)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	h.mu.Lock()
	h.failOn = "broken"
	h.mu.Unlock()
	if err := m.Stage(out.ID, specFor("broken")); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if _, err := m.FinishOutcome(out.ID); err == nil {
		t.Fatal("finish succeeded despite injected apply failure")
	}
	if h.RepoExists("raw") || h.RepoExists("broken") {
		t.Fatalf("rejected deployment left repos: raw=%t broken=%t", h.RepoExists("raw"), h.RepoExists("broken"))
	}
	rejected, err := m.LoadOutcome(out.ID)
	if err != nil || rejected == nil || rejected.Status != OutcomeStatusRejected || rejected.Error == "" {
		t.Fatalf("rejected outcome = %+v (err %v)", rejected, err)
	}
	if len(rejected.CreatedRepos) != 0 {
		t.Fatalf("rejected outcome claims created repos: %v", rejected.CreatedRepos)
	}
	dup, created, err := m.StartWithRequest(req)
	if err != nil {
		t.Fatalf("duplicate start after reject: %v", err)
	}
	if created || !dup.Idempotent || dup.Status != OutcomeStatusRejected || dup.ID != out.ID {
		t.Fatalf("duplicate rejected outcome = %+v created=%t", dup, created)
	}

	// Crash after the first applied operation: server-owned input repo and
	// pipeline residue roll back on recovery, then a retried finish applies
	// exactly once.
	h.mu.Lock()
	h.failOn = ""
	h.mu.Unlock()
	req2 := DeploymentRequest{
		IdempotencyKey: "deploy-crash",
		RequestHash:    "hash-crash",
		Project:        "ml-demo",
		Repos:          []string{"crash-in"},
	}
	out2, _, err := m.StartWithRequest(req2)
	if err != nil {
		t.Fatalf("start crash deployment: %v", err)
	}
	if err := m.Stage(out2.ID, specFor("crashy")); err != nil {
		t.Fatalf("stage crashy: %v", err)
	}
	h.fault = func(step string) error {
		if step == FaultAfterApply {
			return errors.New("injected crash")
		}
		return nil
	}
	if _, err := m.FinishOutcome(out2.ID); err == nil {
		t.Fatal("finish crossed injected crash")
	}
	if !h.RepoExists("crash-in") {
		t.Fatal("crash-in repo missing before recovery")
	}
	h.fault = nil
	m2 := New(h)
	m2.Reconcile()
	if h.RepoExists("crash-in") || h.RepoExists("crashy") {
		t.Fatalf("recovery left repos: crash-in=%t crashy=%t", h.RepoExists("crash-in"), h.RepoExists("crashy"))
	}
	if _, err := h.LoadPipeline("crashy"); err == nil {
		t.Fatal("recovery left pipeline residue")
	}
	if err := m2.Exists(out2.ID); err != nil {
		t.Fatalf("recovery removed staged transaction: %v", err)
	}
	crashOut, err := m2.LoadOutcome(out2.ID)
	if err != nil || crashOut == nil || crashOut.Status != OutcomeStatusOpen {
		t.Fatalf("outcome after crash = %+v (err %v), want open", crashOut, err)
	}
	fin, err := m2.FinishOutcome(out2.ID)
	if err != nil {
		t.Fatalf("retried finish: %v", err)
	}
	if fin.Status != OutcomeStatusFinished || fin.ID != out2.ID {
		t.Fatalf("retried outcome = %+v", fin)
	}
	if !h.RepoExists("crash-in") || !h.RepoExists("crashy") {
		t.Fatalf("retried finish repos: crash-in=%t crashy=%t", h.RepoExists("crash-in"), h.RepoExists("crashy"))
	}
	st, err := h.LoadPipeline("crashy")
	if err != nil || st.Version != 1 {
		t.Fatalf("pipeline after retry = %+v (err %v), want version 1", st, err)
	}
	commits, err := os.ReadDir(filepath.Join(h.dir, "spec-commits"))
	if err != nil || len(commits) != 1 {
		t.Fatalf("spec commits after retry = %d (err %v), want exactly 1", len(commits), err)
	}
}

func TestTwoManagersShareNoState(t *testing.T) {
	h1 := newFakeHost(t)
	h2 := newFakeHost(t)
	m1, m2 := New(h1), New(h2)
	id1 := startTx(t, m1)
	id2 := startTx(t, m2)
	if err := m1.Stage(id1, specFor("only-one")); err != nil {
		t.Fatal(err)
	}
	if err := m2.Stage(id2, specFor("only-two")); err != nil {
		t.Fatal(err)
	}
	ops1, _ := m1.LoadOps(id1)
	ops2, _ := m2.LoadOps(id2)
	if len(ops1) != 1 || ops1[0].Spec.Name != "only-one" {
		t.Fatalf("manager 1 ops = %+v", ops1)
	}
	if len(ops2) != 1 || ops2[0].Spec.Name != "only-two" {
		t.Fatalf("manager 2 ops = %+v", ops2)
	}
	if err := m1.Finish(id1); err != nil {
		t.Fatal(err)
	}
	if _, err := h2.LoadPipeline("only-one"); err == nil {
		t.Fatal("manager 1 write observed by manager 2 state")
	}
}
