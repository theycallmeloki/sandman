package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"sandman/client"
)

// fakeLive implements ApplyClient with transaction semantics matching the
// control plane: staging validates through the shared shape, finish applies
// all staged pipeline ops atomically or none, updates carry a baseline
// version, and missing input repos/secrets reject finish.
type fakeLive struct {
	repos     map[string]bool
	pipelines map[string]fakePipeline
	secrets   map[string]bool
	txs       map[string][]fakeTxOp
	txSeq     int

	mutations       []string
	failCreate      string
	failAfter       int // fail finish after applying N ops, rolling back
	afterStage      func(*fakeLive)
	afterCreateRepo func(*fakeLive, string)
	stagedHookOn    bool
}

type fakePipeline struct {
	Version int
	Info    client.PipelineInfo
}

type fakeTxOp struct {
	Spec     client.Pipeline
	Update   bool
	Baseline int
}

func newFakeLive() *fakeLive {
	return &fakeLive{
		repos:     map[string]bool{},
		pipelines: map[string]fakePipeline{},
		secrets:   map[string]bool{},
		txs:       map[string][]fakeTxOp{},
	}
}

func (f *fakeLive) record(op string) { f.mutations = append(f.mutations, op) }

func (f *fakeLive) ListRepos() ([]client.Repo, error) {
	names := make([]string, 0, len(f.repos))
	for n := range f.repos {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]client.Repo, 0, len(names))
	for _, n := range names {
		out = append(out, client.Repo{Name: n})
	}
	return out, nil
}

func (f *fakeLive) ListPipelines() ([]client.PipelineInfo, error) {
	names := make([]string, 0, len(f.pipelines))
	for n := range f.pipelines {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]client.PipelineInfo, 0, len(names))
	for _, n := range names {
		pi := f.pipelines[n].Info
		pi.Name = n
		pi.Version = f.pipelines[n].Version
		out = append(out, pi)
	}
	return out, nil
}

func (f *fakeLive) ListSecrets() ([]client.SecretInfo, error) {
	names := make([]string, 0, len(f.secrets))
	for n := range f.secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]client.SecretInfo, 0, len(names))
	for _, n := range names {
		out = append(out, client.SecretInfo{Name: n, Type: "Opaque"})
	}
	return out, nil
}

func (f *fakeLive) CreateRepo(name string) error {
	f.record("createRepo:" + name)
	if f.failCreate == name {
		return fmt.Errorf("injected create repo failure for %q", name)
	}
	if f.repos[name] {
		return fmt.Errorf("repo %q already exists", name)
	}
	f.repos[name] = true
	if f.afterCreateRepo != nil {
		f.afterCreateRepo(f, name)
	}
	return nil
}

func (f *fakeLive) DeleteRepo(name string, force bool) error {
	f.record("deleteRepo:" + name)
	if !f.repos[name] {
		return fmt.Errorf("repo %q not found", name)
	}
	delete(f.repos, name)
	return nil
}

func (f *fakeLive) StartTransaction() (string, error) {
	f.record("startTx")
	f.txSeq++
	id := fmt.Sprintf("tx-%d", f.txSeq)
	f.txs[id] = nil
	return id, nil
}

func (f *fakeLive) CreatePipelineTx(p client.Pipeline, tx string) error {
	if _, ok := f.txs[tx]; !ok {
		return fmt.Errorf("transaction %q not found", tx)
	}
	f.record("stage:" + p.Name)
	// Server staging runs the shared validate-and-plan: secret references
	// must exist now, while input repo existence is deferred to finish.
	if p.Transform != nil {
		for _, m := range p.Transform.Secrets {
			if !f.secrets[m.Name] {
				return fmt.Errorf("secret %q not found", m.Name)
			}
		}
	}
	norm := normalizePipelineSpec(p)
	op := fakeTxOp{Spec: norm, Update: p.Update}
	if p.Update {
		if cur, ok := f.pipelines[p.Name]; ok {
			op.Baseline = cur.Version
		}
	}
	f.txs[tx] = append(f.txs[tx], op)
	if f.afterStage != nil && !f.stagedHookOn {
		f.stagedHookOn = true
		f.afterStage(f)
	}
	return nil
}

func (f *fakeLive) FinishTransaction(tx string) error {
	ops, ok := f.txs[tx]
	if !ok {
		return fmt.Errorf("transaction %q not found", tx)
	}
	f.record("finishTx:" + tx)
	if len(ops) == 0 {
		return fmt.Errorf("transaction %q has no operations", tx)
	}
	final := map[string]client.Pipeline{}
	for _, op := range ops {
		final[op.Spec.Name] = op.Spec
	}
	// Validate every op before applying any.
	for _, op := range ops {
		if op.Update {
			cur, exists := f.pipelines[op.Spec.Name]
			if !exists {
				return fmt.Errorf("pipeline %q not found", op.Spec.Name)
			}
			if cur.Version != op.Baseline {
				return fmt.Errorf("pipeline %q was modified outside of transaction", op.Spec.Name)
			}
		} else if _, exists := f.pipelines[op.Spec.Name]; exists {
			return fmt.Errorf("pipeline %q already exists", op.Spec.Name)
		}
		if err := f.validateSpecRepos(op.Spec, final); err != nil {
			return err
		}
	}
	savedPipelines := copyPipelines(f.pipelines)
	savedRepos := copyBools(f.repos)
	applied := 0
	for _, op := range ops {
		v := 1
		if op.Update {
			v = f.pipelines[op.Spec.Name].Version + 1
		}
		info := infoFromSpec(op.Spec)
		info.Version = v
		f.pipelines[op.Spec.Name] = fakePipeline{Version: v, Info: info}
		// Pipeline create implicitly creates its output repo.
		f.repos[op.Spec.Name] = true
		applied++
		if f.failAfter > 0 && applied >= f.failAfter {
			f.pipelines = savedPipelines
			f.repos = savedRepos
			return fmt.Errorf("injected finish failure after %d op(s)", applied)
		}
	}
	delete(f.txs, tx)
	return nil
}

func (f *fakeLive) validateSpecRepos(spec client.Pipeline, final map[string]client.Pipeline) error {
	var repoErr error
	walkInputs(spec.Input, func(in *client.Input) {
		if repoErr != nil || in.Repo == "" || in.Cron != "" || in.Git != nil {
			return
		}
		if _, ok := final[in.Repo]; ok {
			return
		}
		if !f.repos[in.Repo] {
			repoErr = fmt.Errorf("input repo %q not found", in.Repo)
		}
	})
	return repoErr
}

func (f *fakeLive) DeleteTransaction(tx string) error {
	f.record("deleteTx:" + tx)
	if _, ok := f.txs[tx]; !ok {
		return fmt.Errorf("transaction %q not found", tx)
	}
	delete(f.txs, tx)
	return nil
}

func copyPipelines(in map[string]fakePipeline) map[string]fakePipeline {
	out := make(map[string]fakePipeline, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func copyBools(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func infoFromSpec(spec client.Pipeline) client.PipelineInfo {
	return client.PipelineInfo{
		Name:         spec.Name,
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

func (f *fakeLive) outsideUpdate(name, cmd string) {
	cur := f.pipelines[name]
	spec := pipelineFromInfo(cur.Info)
	spec.Name = name
	spec.Description = "external change"
	if spec.Transform != nil {
		spec.Transform.Cmd = []string{cmd}
	}
	v := cur.Version + 1
	info := infoFromSpec(normalizePipelineSpec(spec))
	info.Version = v
	f.pipelines[name] = fakePipeline{Version: v, Info: info}
}

func testProjectYAML(cmd string, extraRepo bool) string {
	repos := "  - name: raw-data\n"
	if extraRepo {
		repos += "  - name: run-logs\n"
	}
	return `apiVersion: sandman/v1
kind: Project
name: ml-demo
repos:
` + repos + `images:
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
      disk: 10G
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
    env:
      LOG_LEVEL: info
    secrets:
      - name: registry-token
        key: token
        envVar: REGISTRY_TOKEN
        mountPath: /sandman/secrets
`
}

func mustParseProject(t *testing.T, yaml string) *Project {
	t.Helper()
	p, rep := Parse("sandman.yaml", []byte(yaml))
	if !rep.Valid {
		t.Fatalf("project did not validate: %+v", rep.Diagnostics)
	}
	return p
}

func TestPlanCreateUpdateNoop(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	f := newFakeLive()
	// An existing downstream pipeline consumes the not-yet-created project
	// output repo, proving the affected-downstream category is reported.
	f.pipelines["consumer"] = fakePipeline{
		Version: 1,
		Info: infoFromSpec(normalizePipelineSpec(client.Pipeline{
			Name: "consumer",
			Transform: &client.Transform{
				Image: "python:3.12-slim",
				Cmd:   []string{"sh", "-c", "cat"},
			},
			Input: &client.Input{Repo: "train", Glob: "/*"},
		})),
	}
	beforeState := fmt.Sprintf("%v|%v|%v", f.repos, f.pipelines, f.secrets)

	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	if len(f.mutations) != 0 {
		t.Fatalf("plan mutated state: %v", f.mutations)
	}
	if after := fmt.Sprintf("%v|%v|%v", f.repos, f.pipelines, f.secrets); after != beforeState {
		t.Fatalf("plan changed server state:\nbefore %s\nafter  %s", beforeState, after)
	}
	if plan.NoChanges {
		t.Fatal("plan against missing state must report changes")
	}
	if !reflect.DeepEqual(plan.NewRepos, []string{"raw-data"}) {
		t.Fatalf("new repos = %v, want [raw-data]", plan.NewRepos)
	}
	if len(plan.Pipelines) != 1 || plan.Pipelines[0].Action != ActionCreate || plan.Pipelines[0].Version != 1 {
		t.Fatalf("pipeline changes = %+v, want create train v1", plan.Pipelines)
	}
	if !reflect.DeepEqual(plan.MissingSecrets, []string{"registry-token"}) {
		t.Fatalf("missing secrets = %v, want [registry-token]", plan.MissingSecrets)
	}
	if len(plan.Resources) != 1 || plan.Resources[0].Name != "gpu-train" ||
		!reflect.DeepEqual(plan.Resources[0].Pipelines, []string{"train"}) ||
		plan.Resources[0].Requests == nil || plan.Resources[0].Requests.GPU != 1 ||
		plan.Resources[0].Limits == nil || plan.Resources[0].Limits.CPU != 4 {
		t.Fatalf("resource requirements = %+v", plan.Resources)
	}
	if !reflect.DeepEqual(plan.AffectedDownstreamPipelines, []string{"consumer"}) {
		t.Fatalf("affected downstream = %v, want [consumer]", plan.AffectedDownstreamPipelines)
	}
	if len(plan.LikelyReprocessing) == 0 {
		t.Fatal("expected likely reprocessing entries")
	}
	foundTrain, foundConsumer := false, false
	for _, r := range plan.LikelyReprocessing {
		if r.Pipeline == "train" {
			foundTrain = true
		}
		if r.Pipeline == "consumer" {
			foundConsumer = true
		}
	}
	if !foundTrain || !foundConsumer {
		t.Fatalf("likely reprocessing missing entries: %+v", plan.LikelyReprocessing)
	}

	// Missing secrets block apply before any mutation.
	if _, err := ApplyPlan(f, p, plan); err == nil {
		t.Fatal("apply with missing secret must fail")
	} else {
		var mse *MissingSecretsError
		if !errors.As(err, &mse) || len(mse.Missing) != 1 || mse.Missing[0] != "registry-token" {
			t.Fatalf("apply missing secret error = %v", err)
		}
		if !strings.Contains(err.Error(), "sandman secret create") {
			t.Fatalf("missing secret error is not actionable: %v", err)
		}
	}
	if len(f.mutations) != 0 {
		t.Fatalf("blocked apply mutated state: %v", f.mutations)
	}

	// Once the secret exists, planning reports it resolved and apply
	// creates exactly the declared repo and pipeline in one transaction.
	f.secrets["registry-token"] = true
	plan, err = PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive after secret: %v", err)
	}
	if len(plan.MissingSecrets) != 0 {
		t.Fatalf("missing secrets after secret created = %v", plan.MissingSecrets)
	}
	res, err := ApplyPlan(f, p, plan)
	if err != nil {
		t.Fatalf("ApplyPlan create: %v", err)
	}
	if res.NoChanges || res.TransactionID == "" ||
		!reflect.DeepEqual(res.CreatedRepos, []string{"raw-data"}) ||
		len(res.CreatedPipelines) != 1 || res.CreatedPipelines[0].Version != 1 {
		t.Fatalf("apply create result = %+v", res)
	}
	if !f.repos["raw-data"] || !f.repos["train"] {
		t.Fatalf("repos after apply = %v, want raw-data and train", f.repos)
	}
	if f.pipelines["train"].Version != 1 {
		t.Fatalf("train version = %d, want 1", f.pipelines["train"].Version)
	}
	joined := strings.Join(f.mutations, ",")
	if !strings.Contains(joined, "startTx") || !strings.Contains(joined, "stage:train") || !strings.Contains(joined, "finishTx:") {
		t.Fatalf("apply did not use transaction APIs: %v", f.mutations)
	}

	// Rerunning against unchanged state is a no-op and opens no
	// transaction.
	mutsBefore := len(f.mutations)
	noop, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive unchanged: %v", err)
	}
	if !noop.NoChanges || len(noop.NewRepos) != 0 || noop.Pipelines[0].Action != ActionNoop || noop.Pipelines[0].Version != 1 {
		t.Fatalf("unchanged plan = %+v", noop)
	}
	res, err = ApplyPlan(f, p, noop)
	if err != nil {
		t.Fatalf("ApplyPlan unchanged: %v", err)
	}
	if !res.NoChanges || res.TransactionID != "" {
		t.Fatalf("unchanged apply result = %+v", res)
	}
	if len(f.mutations) != mutsBefore {
		t.Fatalf("no-op apply mutated state: %v", f.mutations[mutsBefore:])
	}

	// Update: a changed command is detected with the new version and
	// applied as a staged pipeline update.
	pUpd := mustParseProject(t, testProjectYAML("python train2.py", false))
	updPlan, err := PlanLive(f, pUpd, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive update: %v", err)
	}
	if updPlan.NoChanges || len(updPlan.Pipelines) != 1 || updPlan.Pipelines[0].Action != ActionUpdate ||
		updPlan.Pipelines[0].CurrentVersion != 1 || updPlan.Pipelines[0].Version != 2 ||
		!reflect.DeepEqual(updPlan.Pipelines[0].ChangedFields, []string{"transform"}) {
		t.Fatalf("update plan = %+v", updPlan.Pipelines)
	}
	if len(updPlan.NewRepos) != 0 {
		t.Fatalf("update plan new repos = %v, want none", updPlan.NewRepos)
	}
	updRes, err := ApplyPlan(f, pUpd, updPlan)
	if err != nil {
		t.Fatalf("ApplyPlan update: %v", err)
	}
	if len(updRes.UpdatedPipelines) != 1 || updRes.UpdatedPipelines[0].Version != 2 || len(updRes.CreatedPipelines) != 0 {
		t.Fatalf("update apply result = %+v", updRes)
	}
	if f.pipelines["train"].Version != 2 {
		t.Fatalf("train version after update = %d, want 2", f.pipelines["train"].Version)
	}
	afterUpd, err := PlanLive(f, pUpd, "sandman.yaml")
	if err != nil || !afterUpd.NoChanges {
		t.Fatalf("plan after update = %+v (err %v)", afterUpd, err)
	}
}

func TestApplyMissingSecretsAndRepoRollback(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", true))
	f := newFakeLive()
	f.secrets["registry-token"] = true
	f.failCreate = "run-logs"

	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	if !reflect.DeepEqual(plan.NewRepos, []string{"raw-data", "run-logs"}) {
		t.Fatalf("new repos = %v", plan.NewRepos)
	}
	if _, err := ApplyPlan(f, p, plan); err == nil || !strings.Contains(err.Error(), "injected create repo failure") {
		t.Fatalf("ApplyPlan repo failure = %v", err)
	}
	if f.repos["raw-data"] || f.repos["run-logs"] {
		t.Fatalf("repos left after failed apply: %v", f.repos)
	}
	if len(f.pipelines) != 0 {
		t.Fatalf("pipelines left after failed apply: %v", f.pipelines)
	}
	if len(f.txs) != 0 {
		t.Fatalf("open transactions left after failed apply: %v", f.txs)
	}
}

func TestApplyRollbackOnMidApplyFailure(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	f := newFakeLive()
	f.secrets["registry-token"] = true
	f.failAfter = 1 // fail after applying the first staged op

	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	if _, err := ApplyPlan(f, p, plan); err == nil || !strings.Contains(err.Error(), "injected finish failure") {
		t.Fatalf("ApplyPlan finish failure = %v", err)
	}
	if len(f.pipelines) != 0 || f.repos["raw-data"] || f.repos["train"] {
		t.Fatalf("partial deployment after rollback: repos=%v pipelines=%v", f.repos, f.pipelines)
	}
	if len(f.txs) != 0 {
		t.Fatalf("transaction not aborted after failure: %v", f.txs)
	}
}

func TestApplyDetectsConcurrentDrift(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))

	// Drift before apply: a planned create's pipeline appears concurrently.
	f := newFakeLive()
	f.secrets["registry-token"] = true
	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	f.pipelines["train"] = fakePipeline{
		Version: 1,
		Info: infoFromSpec(normalizePipelineSpec(client.Pipeline{
			Name:      "train",
			Transform: &client.Transform{Image: "python:3.12-slim", Cmd: []string{"sh", "-c", "other"}},
			Input:     &client.Input{Repo: "raw-data", Glob: "/*.csv"},
		})),
	}
	mutsBefore := len(f.mutations)
	if _, err := ApplyPlan(f, p, plan); err == nil {
		t.Fatal("apply must refuse concurrent drift")
	} else {
		var de *DriftError
		if !errors.As(err, &de) || !strings.Contains(err.Error(), "concurrent drift") {
			t.Fatalf("drift error = %v", err)
		}
	}
	if len(f.mutations) != mutsBefore {
		t.Fatalf("drift apply mutated state: %v", f.mutations[mutsBefore:])
	}

	// Drift on update before apply: the live pipeline changed version.
	f2 := newFakeLive()
	f2.secrets["registry-token"] = true
	basePlan, _ := PlanLive(f2, p, "sandman.yaml")
	if _, err := ApplyPlan(f2, p, basePlan); err != nil {
		t.Fatalf("seed apply: %v", err)
	}
	pUpd := mustParseProject(t, testProjectYAML("python train2.py", false))
	updPlan, err := PlanLive(f2, pUpd, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive update: %v", err)
	}
	f2.outsideUpdate("train", "python external.py")
	mutsBefore = len(f2.mutations)
	if _, err := ApplyPlan(f2, pUpd, updPlan); err == nil || !strings.Contains(err.Error(), "changed concurrently") {
		t.Fatalf("update drift error = %v", err)
	}
	if len(f2.mutations) != mutsBefore {
		t.Fatalf("update drift apply mutated state: %v", f2.mutations[mutsBefore:])
	}
	if f2.pipelines["train"].Version != 2 {
		t.Fatalf("external version overwritten: %d", f2.pipelines["train"].Version)
	}

	// Drift between staging and finish: the transaction baseline check
	// refuses the apply and ApplyPlan rolls back created repos and the
	// open transaction.
	f3 := newFakeLive()
	f3.secrets["registry-token"] = true
	seedPlan, err := PlanLive(f3, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive seed: %v", err)
	}
	if _, err := ApplyPlan(f3, p, seedPlan); err != nil {
		t.Fatalf("seed apply: %v", err)
	}
	f3.mutations = nil
	f3.afterCreateRepo = func(fl *fakeLive, name string) {
		if name == "run-logs" {
			fl.outsideUpdate("train", "python racing.py")
		}
	}
	// Add a new repo so rollback has a repository to remove too.
	pRace := mustParseProject(t, testProjectYAML("python train2.py", true))
	racePlan, err := PlanLive(f3, pRace, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive race with repo: %v", err)
	}
	if _, err := ApplyPlan(f3, pRace, racePlan); err == nil || !strings.Contains(err.Error(), "outside of transaction") {
		t.Fatalf("race finish error = %v", err)
	}
	if f3.repos["run-logs"] {
		t.Fatalf("new repo not rolled back after race: %v", f3.repos)
	}
	if !f3.repos["raw-data"] {
		t.Fatalf("existing repo removed after race rollback: %v", f3.repos)
	}
	if len(f3.txs) != 0 {
		t.Fatalf("transaction left open after race: %v", f3.txs)
	}
	if f3.pipelines["train"].Version != 2 {
		t.Fatalf("racing pipeline version = %d, want 2 (external update preserved)", f3.pipelines["train"].Version)
	}
}

func TestApplyReposOnlyAndJSShape(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	f := newFakeLive()
	f.secrets["registry-token"] = true
	basePlan, _ := PlanLive(f, p, "sandman.yaml")
	if _, err := ApplyPlan(f, p, basePlan); err != nil {
		t.Fatalf("base apply: %v", err)
	}
	// Adding an unused declared repo changes only repos.
	pMore := mustParseProject(t, testProjectYAML("python train.py", true))
	plan, err := PlanLive(f, pMore, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive repo-only: %v", err)
	}
	if plan.NoChanges || !reflect.DeepEqual(plan.NewRepos, []string{"run-logs"}) {
		t.Fatalf("repo-only plan = %+v", plan)
	}
	for _, ch := range plan.Pipelines {
		if ch.Action != ActionNoop {
			t.Fatalf("repo-only plan pipeline change = %+v, want noop", ch)
		}
	}
	mutsBefore := len(f.mutations)
	res, err := ApplyPlan(f, pMore, plan)
	if err != nil {
		t.Fatalf("ApplyPlan repo-only: %v", err)
	}
	if res.TransactionID != "" || !reflect.DeepEqual(res.CreatedRepos, []string{"run-logs"}) {
		t.Fatalf("repo-only result = %+v", res)
	}
	if strings.Contains(strings.Join(f.mutations[mutsBefore:], ","), "startTx") {
		t.Fatalf("repo-only apply opened a transaction: %v", f.mutations[mutsBefore:])
	}
	// JSON shape keeps stable field names.
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"newRepos"`, `"pipelines"`, `"missingSecrets"`, `"resources"`, `"affectedDownstreamPipelines"`, `"likelyReprocessing"`, `"noChanges"`} {
		if !strings.Contains(string(b), key) {
			t.Fatalf("plan JSON missing %s: %s", key, b)
		}
	}
}
