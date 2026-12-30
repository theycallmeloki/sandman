package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/quality"
	"sandman/internal/store"
)

func waitForCondition(t *testing.T, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestJobPhaseDurationsReportedInJobAndExplain(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name:      "phase-report",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `printf done > "${OUT}/out.txt"`}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	rec := rpTriggerAndWait(t, d, p.Name, cm)
	if rec.State != stateSuccess {
		t.Fatalf("job state = %s (%s), want success", rec.State, rec.Reason)
	}
	job, err := d.inspectJob(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Phases == nil {
		t.Fatal("job phases missing")
	}
	ph := job.Phases
	if ph.WaitingSeconds < 0 || ph.PlacementSeconds < 0 || ph.PreparationSeconds <= 0 ||
		ph.EvaluationSeconds < 0 || ph.PublicationSeconds <= 0 || ph.TotalSeconds < ph.PreparationSeconds {
		t.Fatalf("phase durations = %+v", ph)
	}
	if ph.TimedOutPhase != "" {
		t.Fatalf("unexpected timed out phase = %q", ph.TimedOutPhase)
	}
	explain, err := d.explainJob(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if explain.Phases == nil || *explain.Phases != *ph {
		t.Fatalf("explain phases = %+v, job phases = %+v", explain.Phases, ph)
	}
	// Reloaded record projects the same deterministic phase durations.
	reloaded, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	again := reloaded.Listing()
	if again.Phases == nil || *again.Phases != *ph {
		t.Fatalf("reloaded phases = %+v, want %+v", again.Phases, ph)
	}
}

func TestPreparationTimeoutEnforcedWithPhaseEvidence(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{
		state: state, name: "prep-timeout", store: store.New(state),
		hosts: newHostRegistry(time.Minute), runner: &blockingRunner{},
		running: map[string]*runningJob{},
	}
	if err := d.store.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, d.store, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name: "prep-timeout-pipe",
		Transform: &client.Transform{
			Cmd: []string{"true"}, PreparationTimeout: "50ms",
		},
		Input: &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	job := rpTriggerAndWait(t, d, p.Name, cm)
	if job.State != stateKilled || !job.TimedOut || job.Timeout == nil ||
		job.Timeout.Phase != "preparation" || !strings.HasPrefix(job.Timeout.Reason, "phase_timeout:preparation:") ||
		!strings.HasPrefix(job.Reason, "phase_timeout:preparation:") {
		t.Fatalf("preparation timeout job = state=%s timedOut=%t timeout=%+v reason=%q", job.State, job.TimedOut, job.Timeout, job.Reason)
	}
	if pj := job.Listing(); pj.Phases == nil || pj.Phases.TimedOutPhase != "preparation" || pj.Phases.PreparationSeconds <= 0 {
		t.Fatalf("preparation timeout phases = %+v", pj.Phases)
	}
	explain, err := d.explainJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if explain.Phases == nil || explain.Phases.TimedOutPhase != "preparation" {
		t.Fatalf("explain phases = %+v", explain.Phases)
	}
	waitForJobCleanup(t, d, "preparation timeout job cleanup", func() bool {
		return d.countRunningJobs() == 0
	})
	waitTerminalDeliveries(t, d)
}

func TestWaitingPhaseTimeoutEnforcedWhileQueued(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &blockingRunner{}
	d := &daemon{
		state: state, name: "wait-timeout", store: store.New(state),
		hosts: newHostRegistry(time.Minute), runner: r,
		running: map[string]*runningJob{},
	}
	if err := d.store.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, d.store, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name: "wait-timeout-pipe",
		Transform: &client.Transform{
			Cmd: []string{"true"}, QueueTimeout: "80ms",
		},
		Input: &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	j1, err := d.runPipeline(p.Name, []string{c1.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, "first job running in blocking runner", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.alive) > 0
	})
	c2 := ibCommit(t, d.store, "in", "master", map[string]string{"a.txt": "B"})
	j2, err := d.runPipeline(p.Name, []string{c2.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	second := rpWaitTerminal(t, d, j2.ID)
	if second.State != stateKilled || !second.TimedOut || second.Timeout == nil ||
		second.Timeout.Phase != "waiting" || !strings.HasPrefix(second.Timeout.Reason, "phase_timeout:waiting:") ||
		second.ExecutionStarted != "" {
		t.Fatalf("queued timeout job = state=%s timedOut=%t timeout=%+v execStarted=%q reason=%q",
			second.State, second.TimedOut, second.Timeout, second.ExecutionStarted, second.Reason)
	}
	if sj := second.Listing(); sj.Phases == nil || sj.Phases.TimedOutPhase != "waiting" || sj.Phases.WaitingSeconds <= 0 {
		t.Fatalf("queued timeout phases = %+v", sj.Phases)
	}
	// Release the blocking first job so cleanup does not leak its goroutine.
	if err := d.cancelJob(j1.ID); err != nil {
		t.Fatalf("cancel blocking job: %v", err)
	}
	waitForJobCleanup(t, d, "queued timeout job cleanup", func() bool {
		return d.countRunningJobs() == 0
	})
	waitTerminalDeliveries(t, d)
}

type blockingPlacer struct{}

func (blockingPlacer) Place(_ pipelineRec, rj *runningJob, _ *jobRec) jobPlacement {
	if rj != nil {
		<-rj.cancelCh
	}
	return jobPlacement{Cancelled: true}
}

func TestPlacementTimeoutEnforced(t *testing.T) {
	d, _, pl, id, _, orch := newOrchestrationFixture(t, false)
	pl.Pipeline.Transform = &client.Transform{
		Image: "alpine", Cmd: []string{"true"}, PlacementTimeout: "30ms",
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	orch.placement = blockingPlacer{}
	done := make(chan struct{})
	go func() {
		orch.Run(pl, nil, id, "", nil, d.running[id])
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("orchestrator deadlocked during placement timeout")
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != stateKilled || !rec.TimedOut || rec.Timeout == nil ||
		rec.Timeout.Phase != "placement" || !strings.HasPrefix(rec.Reason, "phase_timeout:placement:") {
		t.Fatalf("placement timeout job = state=%s timedOut=%t timeout=%+v reason=%q", rec.State, rec.TimedOut, rec.Timeout, rec.Reason)
	}
	job := rec.Listing()
	if job.Phases == nil || job.Phases.TimedOutPhase != "placement" || job.Phases.PlacementSeconds <= 0 {
		t.Fatalf("placement timeout phases = %+v", job.Phases)
	}
}

type delayedSuccessSettlement struct {
	jobSettlement
	delay time.Duration
}

func (s *delayedSuccessSettlement) SuccessOutput(open client.Commit, killed bool) {
	time.Sleep(s.delay)
	s.jobSettlement.SuccessOutput(open, killed)
}

type delayedSettlementFactory struct {
	inner jobSettlementFactory
	delay time.Duration
}

func (f delayedSettlementFactory) New(pl pipelineRec, rec *jobRec, outDir string) jobSettlement {
	return &delayedSuccessSettlement{jobSettlement: f.inner.New(pl, rec, outDir), delay: f.delay}
}

func TestPublicationTimeoutEnforced(t *testing.T) {
	d, _, pl, id, _, orch := newOrchestrationFixture(t, true)
	pl.Pipeline.Transform = &client.Transform{
		Image: "alpine", Cmd: []string{"true"}, PublicationTimeout: "40ms",
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.outputs = &stubOutputs{daemonJobOutputHandler: daemonJobOutputHandler{d: d}}
	orch.dispatch = &stubDispatcher{}
	orch.settlements = delayedSettlementFactory{inner: daemonJobSettlementFactory{d: d}, delay: 150 * time.Millisecond}
	done := make(chan struct{})
	go func() {
		orch.Run(pl, nil, id, "", nil, d.running[id])
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("orchestrator deadlocked during publication timeout")
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != stateKilled || !rec.TimedOut || rec.Timeout == nil ||
		rec.Timeout.Phase != "publication" || !strings.HasPrefix(rec.Reason, "phase_timeout:publication:") {
		t.Fatalf("publication timeout job = state=%s timedOut=%t timeout=%+v reason=%q", rec.State, rec.TimedOut, rec.Timeout, rec.Reason)
	}
	job := rec.Listing()
	if job.Phases == nil || job.Phases.TimedOutPhase != "publication" || job.Phases.PublicationSeconds <= 0 {
		t.Fatalf("publication timeout phases = %+v", job.Phases)
	}
}

func TestTotalDeadlineTakesPrecedenceOverLongerPhaseTimeout(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{
		state: state, name: "total-precedence", store: store.New(state),
		hosts: newHostRegistry(time.Minute), runner: &blockingRunner{},
		running: map[string]*runningJob{},
	}
	if err := d.store.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, d.store, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name: "total-precedence-pipe",
		Transform: &client.Transform{
			Cmd: []string{"true"}, JobTimeout: "40ms", PreparationTimeout: "200ms",
		},
		Input: &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	job := rpTriggerAndWait(t, d, p.Name, cm)
	if job.State != stateKilled || !job.TimedOut || job.Timeout == nil ||
		job.Timeout.Phase != "" || !strings.HasPrefix(job.Timeout.Reason, "job_timeout:") ||
		!strings.HasPrefix(job.Reason, "job_timeout:") {
		t.Fatalf("total precedence job = state=%s timedOut=%t timeout=%+v reason=%q", job.State, job.TimedOut, job.Timeout, job.Reason)
	}
	if pj := job.Listing(); pj.Phases == nil || pj.Phases.TimedOutPhase != "" {
		t.Fatalf("total precedence phases = %+v", pj.Phases)
	}
	waitForJobCleanup(t, d, "total precedence job cleanup", func() bool {
		return d.countRunningJobs() == 0
	})
	waitTerminalDeliveries(t, d)
}

type blockingQualityEvaluator struct{}

func (blockingQualityEvaluator) EvaluateJobQuality(pipelineRec, *jobRec, string) (quality.Report, error) {
	return quality.Report{}, nil
}

func (blockingQualityEvaluator) EvaluateJobQualityContext(ctx context.Context, _ pipelineRec, _ *jobRec, _ string) (quality.Report, error) {
	<-ctx.Done()
	return quality.Report{}, ctx.Err()
}

func TestEvaluationTimeoutEnforced(t *testing.T) {
	d, _, pl, id, _, orch := newOrchestrationFixture(t, true)
	pl.Pipeline.Transform = &client.Transform{
		Image: "alpine", Cmd: []string{"true"}, EvaluationTimeout: "30ms",
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.outputs = &stubOutputs{daemonJobOutputHandler: daemonJobOutputHandler{d: d}}
	orch.dispatch = &stubDispatcher{}
	orch.quality = blockingQualityEvaluator{}

	done := make(chan struct{})
	go func() {
		orch.Run(pl, nil, id, "", nil, d.running[id])
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("orchestrator deadlocked during evaluation timeout")
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != stateKilled || !rec.TimedOut || rec.Timeout == nil ||
		rec.Timeout.Phase != "evaluation" || !strings.HasPrefix(rec.Reason, "phase_timeout:evaluation:") {
		t.Fatalf("evaluation timeout job = state=%s timedOut=%t timeout=%+v reason=%q", rec.State, rec.TimedOut, rec.Timeout, rec.Reason)
	}
	job := rec.Listing()
	if job.Phases == nil || job.Phases.TimedOutPhase != "evaluation" || job.Phases.EvaluationSeconds <= 0 {
		t.Fatalf("evaluation timeout phases = %+v", job.Phases)
	}
}
