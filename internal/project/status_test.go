package project

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"sandman/client"
)

type statusFake struct {
	*fakeLive
	health           client.HealthReport
	jobs             []client.Job
	explains         map[string]client.ExplainPipeline
	jobExplains      map[string]client.ExplainJob
	transactions     []client.Transaction
	queries          []client.JobQuery
	explainPipeCalls []string
	explainJobCalls  []string
}

func newStatusFake() *statusFake {
	return &statusFake{
		fakeLive:    newFakeLive(),
		explains:    map[string]client.ExplainPipeline{},
		jobExplains: map[string]client.ExplainJob{},
	}
}

func (s *statusFake) Health() (client.HealthReport, error) {
	return s.health, nil
}

func (s *statusFake) QueryJobs(q client.JobQuery) (client.JobPage, error) {
	s.queries = append(s.queries, q)
	states := map[string]bool{}
	for _, st := range q.States {
		states[st] = true
	}
	var matching []client.Job
	for _, j := range s.jobs {
		if q.Pipeline != "" && j.Pipeline != q.Pipeline {
			continue
		}
		if len(states) > 0 && !states[j.State] {
			continue
		}
		matching = append(matching, j)
	}
	sort.Slice(matching, func(i, j int) bool {
		if matching[i].Started != matching[j].Started {
			return matching[i].Started > matching[j].Started
		}
		return matching[i].ID < matching[j].ID
	})
	total := len(matching)
	limit := q.Limit
	if limit <= 0 {
		limit = total
	}
	if len(matching) > limit {
		matching = matching[:limit]
	}
	if matching == nil {
		matching = []client.Job{}
	}
	return client.JobPage{
		Jobs:    matching,
		Total:   total,
		Limit:   limit,
		HasMore: total > len(matching),
	}, nil
}

func (s *statusFake) ExplainPipeline(name string) (client.ExplainPipeline, error) {
	s.explainPipeCalls = append(s.explainPipeCalls, name)
	if ex, ok := s.explains[name]; ok {
		return ex, nil
	}
	pi, ok := s.pipelines[name]
	if !ok {
		return client.ExplainPipeline{}, fmt.Errorf("pipeline %q not found", name)
	}
	state := pi.Info.State
	if state == "" {
		state = "running"
	}
	return client.ExplainPipeline{
		Name:    name,
		State:   state,
		Reason:  pi.Info.Reason,
		Stopped: pi.Info.Stopped,
		Ready:   true,
		Version: pi.Version,
		Inputs:  []client.ExplainPipelineInput{},
		Workers: []client.ExplainWorkerEval{},
	}, nil
}

func (s *statusFake) ExplainJob(id string) (client.ExplainJob, error) {
	s.explainJobCalls = append(s.explainJobCalls, id)
	if ex, ok := s.jobExplains[id]; ok {
		return ex, nil
	}
	for _, j := range s.jobs {
		if j.ID == id {
			return client.ExplainJob{
				ID:       j.ID,
				Pipeline: j.Pipeline,
				State:    j.State,
				Reason:   j.Reason,
				Started:  j.Started,
				Finished: j.Finished,
			}, nil
		}
	}
	return client.ExplainJob{}, fmt.Errorf("job %q not found", id)
}

func (s *statusFake) ListTransactions() ([]client.Transaction, error) {
	out := append([]client.Transaction{}, s.transactions...)
	return out, nil
}

func deployStatusProject(t *testing.T, p *Project, f *fakeLive) {
	t.Helper()
	if !f.secrets["registry-token"] {
		f.secrets["registry-token"] = true
	}
	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	if _, err := ApplyPlan(f, p, plan); err != nil {
		t.Fatalf("ApplyPlan: %v", err)
	}
}

func TestStatusFreshNotDeployed(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	sf := newStatusFake()

	rep, err := StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	if len(sf.mutations) != 0 {
		t.Fatalf("status mutated live state: %v", sf.mutations)
	}
	if rep.Status != StatusNotDeployed {
		t.Fatalf("status = %q, want %q", rep.Status, StatusNotDeployed)
	}
	if rep.Project != "ml-demo" || rep.File != "sandman.yaml" {
		t.Fatalf("report identity = %q/%q", rep.Project, rep.File)
	}
	if len(rep.Repos) != 1 || rep.Repos[0].Name != "raw-data" || rep.Repos[0].Deployed {
		t.Fatalf("repos = %+v, want raw-data missing", rep.Repos)
	}
	if len(rep.Pipelines) != 1 {
		t.Fatalf("pipelines = %+v", rep.Pipelines)
	}
	ps := rep.Pipelines[0]
	if ps.Name != "train" || ps.Deployed || ps.Change != ActionCreate ||
		ps.CurrentVersion != 0 || ps.NextVersion != 1 {
		t.Fatalf("pipeline status = %+v", ps)
	}
	if !rep.Drift.Changed ||
		!reflect.DeepEqual(rep.Drift.NewRepos, []string{"raw-data"}) ||
		!reflect.DeepEqual(rep.Drift.MissingSecrets, []string{"registry-token"}) ||
		!reflect.DeepEqual(rep.Drift.ChangedPipelines, []string{"train"}) {
		t.Fatalf("drift = %+v", rep.Drift)
	}
	if rep.Jobs.Queued != 0 || rep.Jobs.Failed != 0 ||
		len(rep.Jobs.QueuedJobs) != 0 || len(rep.Jobs.RecentFailures) != 0 {
		t.Fatalf("jobs = %+v", rep.Jobs)
	}
	if len(sf.queries) != 0 || len(sf.explainPipeCalls) != 0 {
		t.Fatalf("undeployed project issued job/explain calls: queries=%v explains=%v",
			sf.queries, sf.explainPipeCalls)
	}
	if rep.Jobs.QueuedJobs == nil || rep.Jobs.RecentFailures == nil ||
		rep.Transactions.Open == nil || rep.Transactions.Interrupted == nil {
		t.Fatalf("report contains nil JSON arrays: %+v", rep)
	}
}

func TestStatusDeployedInSync(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	sf := newStatusFake()
	deployStatusProject(t, p, sf.fakeLive)
	beforeMutations := len(sf.mutations)

	rep, err := StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	if len(sf.mutations) != beforeMutations {
		t.Fatalf("status mutated live state: %v", sf.mutations[beforeMutations:])
	}
	if rep.Status != StatusInSync {
		t.Fatalf("status = %q, want %q (drift=%+v jobs=%+v)", rep.Status, StatusInSync, rep.Drift, rep.Jobs)
	}
	if rep.Drift.Changed || len(rep.Drift.NewRepos) != 0 ||
		len(rep.Drift.MissingSecrets) != 0 || len(rep.Drift.ChangedPipelines) != 0 {
		t.Fatalf("drift = %+v, want none", rep.Drift)
	}
	if len(rep.Repos) != 1 || !rep.Repos[0].Deployed {
		t.Fatalf("repos = %+v, want raw-data deployed", rep.Repos)
	}
	if len(rep.Pipelines) != 1 {
		t.Fatalf("pipelines = %+v", rep.Pipelines)
	}
	ps := rep.Pipelines[0]
	if ps.Name != "train" || !ps.Deployed || ps.Change != ActionNoop ||
		ps.CurrentVersion != 1 || ps.NextVersion != 1 {
		t.Fatalf("pipeline status = %+v", ps)
	}
	if ps.Health.State != "running" || !ps.Health.Ready || ps.Health.Stopped ||
		ps.Health.Queued != 0 || ps.Health.Running != 0 || ps.Health.Failed != 0 {
		t.Fatalf("pipeline health = %+v", ps.Health)
	}
	if length := len(sf.queries); length != 4 {
		t.Fatalf("job queries = %d, want 4 bounded queries (queued, failed, last run, output)", length)
	}
	for _, q := range sf.queries {
		if q.Pipeline != "train" {
			t.Fatalf("job query not scoped to declared pipeline: %+v", q)
		}
		if q.Limit <= 0 || q.Limit > statusMaxQueuedJobsPerPipeline {
			t.Fatalf("job query limit = %d, want bounded", q.Limit)
		}
	}
}

func TestStatusDrifted(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	sf := newStatusFake()
	deployStatusProject(t, p, sf.fakeLive)
	beforeMutations := len(sf.mutations)

	pLocal := mustParseProject(t, testProjectYAML("python train2.py", false))
	rep, err := StatusLive(sf, pLocal, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	if rep.Status != StatusDrifted {
		t.Fatalf("status = %q, want %q", rep.Status, StatusDrifted)
	}
	if len(sf.mutations) != beforeMutations {
		t.Fatalf("status mutated live state: %v", sf.mutations[beforeMutations:])
	}
	if !rep.Drift.Changed || !reflect.DeepEqual(rep.Drift.ChangedPipelines, []string{"train"}) ||
		len(rep.Drift.NewRepos) != 0 || len(rep.Drift.MissingSecrets) != 0 {
		t.Fatalf("drift = %+v", rep.Drift)
	}
	ps := rep.Pipelines[0]
	if !ps.Deployed || ps.CurrentVersion != 1 || ps.NextVersion != 2 || ps.Change != ActionUpdate ||
		!reflect.DeepEqual(ps.ChangedFields, []string{"transform"}) {
		t.Fatalf("pipeline status = %+v", ps)
	}
}

func TestStatusFailedPipelineAndJobs(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	sf := newStatusFake()
	deployStatusProject(t, p, sf.fakeLive)
	beforeMutations := len(sf.mutations)

	cur := sf.pipelines["train"]
	cur.Info.State = "failure"
	cur.Info.Reason = "boom"
	sf.pipelines["train"] = cur
	sf.explains["train"] = client.ExplainPipeline{
		Name: "train", State: "failure", Reason: "boom", Ready: false, Version: 1,
		WaitingReasons: []string{"boom"},
		QueuedJobs: []client.ExplainQueuedJob{{
			ID: "q1", Pipeline: "train", State: "queued",
			Started: "2026-01-01T00:00:03Z", QueueAgeSeconds: 12,
			Blockers: []string{"no eligible worker"},
		}},
		RunningJobs: []client.ExplainQueuedJob{},
	}
	sf.jobs = []client.Job{
		{ID: "j-fail", Pipeline: "train", State: "failure", Reason: "exit 1",
			Started: "2026-01-01T00:00:01Z", Finished: "2026-01-01T00:00:02Z"},
		{ID: "q1", Pipeline: "train", State: "queued", Started: "2026-01-01T00:00:03Z"},
		{ID: "j-other", Pipeline: "other", State: "failure", Reason: "ignored"},
	}
	sf.jobExplains["j-fail"] = client.ExplainJob{
		ID: "j-fail", Pipeline: "train", State: "failure", Outcome: "failed",
		Reason: "exit 1", Started: "2026-01-01T00:00:01Z", Finished: "2026-01-01T00:00:02Z",
		Blockers: []string{"upstream input missing"},
		Attempts: client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{{
			ID: "d1", Outcome: "failed", Tries: 3, Reason: "bad input",
		}}},
	}

	rep, err := StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	if rep.Status != StatusFailed {
		t.Fatalf("status = %q, want %q", rep.Status, StatusFailed)
	}
	if len(sf.mutations) != beforeMutations {
		t.Fatalf("status mutated live state: %v", sf.mutations[beforeMutations:])
	}
	ps := rep.Pipelines[0]
	if ps.Health.State != "failure" || ps.Health.Ready || ps.Health.Reason != "boom" ||
		!reflect.DeepEqual(ps.Health.WaitingReasons, []string{"boom"}) ||
		ps.Health.Hint != "sandman explain pipeline train" {
		t.Fatalf("pipeline health = %+v", ps.Health)
	}
	if ps.Health.Queued != 1 || ps.Health.Failed != 1 {
		t.Fatalf("pipeline job counts = queued %d failed %d", ps.Health.Queued, ps.Health.Failed)
	}
	if rep.Jobs.Queued != 1 || rep.Jobs.Failed != 1 {
		t.Fatalf("jobs = %+v", rep.Jobs)
	}
	if len(rep.Jobs.QueuedJobs) != 1 {
		t.Fatalf("queued jobs = %+v", rep.Jobs.QueuedJobs)
	}
	q := rep.Jobs.QueuedJobs[0]
	if q.ID != "q1" || q.Pipeline != "train" || q.State != "queued" ||
		!reflect.DeepEqual(q.Blockers, []string{"no eligible worker"}) ||
		q.Hint != "sandman explain job q1" {
		t.Fatalf("queued job = %+v", q)
	}
	if len(rep.Jobs.RecentFailures) != 1 {
		t.Fatalf("recent failures = %+v", rep.Jobs.RecentFailures)
	}
	fj := rep.Jobs.RecentFailures[0]
	if fj.ID != "j-fail" || fj.Pipeline != "train" || fj.Outcome != "failed" ||
		fj.Reason != "exit 1" || fj.Hint != "sandman explain job j-fail" ||
		!reflect.DeepEqual(fj.Blockers, []string{"upstream input missing"}) ||
		len(fj.FailedDatums) != 1 || fj.FailedDatums[0].Reason != "bad input" ||
		fj.FailedDatums[0].Tries != 3 {
		t.Fatalf("failed job = %+v", fj)
	}
	for _, call := range sf.explainJobCalls {
		if strings.Contains(call, "j-other") {
			t.Fatalf("explained job outside project: %v", sf.explainJobCalls)
		}
	}
	for _, query := range sf.queries {
		if query.Pipeline != "train" {
			t.Fatalf("queried jobs outside project: %+v", query)
		}
	}
}

func TestStatusTransactionsProjectScoped(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	sf := newStatusFake()
	deployStatusProject(t, p, sf.fakeLive)
	sf.transactions = []client.Transaction{
		{ID: "tx-open", Ops: []client.TxOpView{
			{Kind: "update", Pipeline: "train"},
			{Kind: "create", Pipeline: "elsewhere"},
		}},
		{ID: "tx-other", Ops: []client.TxOpView{{Kind: "create", Pipeline: "elsewhere"}}},
	}

	rep, err := StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	if rep.Status != StatusInSync {
		t.Fatalf("status = %q, want %q", rep.Status, StatusInSync)
	}
	if len(rep.Transactions.Open) != 1 {
		t.Fatalf("open transactions = %+v", rep.Transactions.Open)
	}
	tx := rep.Transactions.Open[0]
	if tx.ID != "tx-open" || tx.State != "open" || len(tx.Ops) != 1 ||
		tx.Ops[0].Kind != "update" || tx.Ops[0].Pipeline != "train" {
		t.Fatalf("transaction = %+v", tx)
	}
	if len(rep.Transactions.Interrupted) != 0 {
		t.Fatalf("interrupted = %v", rep.Transactions.Interrupted)
	}

	// An interrupted transaction touching a declared pipeline makes the
	// project failed while remaining visible in the transaction report.
	sf.health.InterruptedTransactionIDs = []string{"tx-open"}
	rep, err = StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive interrupted: %v", err)
	}
	if rep.Status != StatusFailed {
		t.Fatalf("status = %q, want %q", rep.Status, StatusFailed)
	}
	if len(rep.Transactions.Interrupted) != 1 || rep.Transactions.Interrupted[0] != "tx-open" {
		t.Fatalf("interrupted = %v", rep.Transactions.Interrupted)
	}
	if len(rep.Transactions.Open) != 1 || rep.Transactions.Open[0].State != "interrupted" {
		t.Fatalf("open transaction state = %+v", rep.Transactions.Open)
	}
}

func TestStatusProjectErrors(t *testing.T) {
	if _, err := StatusLive(newStatusFake(), nil, "sandman.yaml"); err == nil ||
		!strings.Contains(err.Error(), "nil project") {
		t.Fatalf("nil project error = %v", err)
	}

	invalid := &Project{}
	if _, err := StatusLive(newStatusFake(), invalid, "sandman.yaml"); err == nil ||
		!errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid project error = %v, want ErrInvalid", err)
	}

	_, rep := ParseFile("/no/such/sandman.yaml")
	if rep.Valid || len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Code != "io" ||
		!strings.Contains(rep.Diagnostics[0].Message, "cannot read project file") {
		t.Fatalf("missing file report = %+v", rep)
	}
}

type statusErrorFake struct {
	*statusFake
	explainErr   error
	queryErrPipe string
	queryErrOn   bool
}

func (s *statusErrorFake) ExplainPipeline(name string) (client.ExplainPipeline, error) {
	if s.explainErr != nil {
		return client.ExplainPipeline{}, s.explainErr
	}
	return s.statusFake.ExplainPipeline(name)
}

func (s *statusErrorFake) QueryJobs(q client.JobQuery) (client.JobPage, error) {
	if s.queryErrOn && q.Pipeline == s.queryErrPipe && len(q.States) == 1 && q.States[0] == "success" {
		return client.JobPage{}, errors.New("job index unavailable")
	}
	return s.statusFake.QueryJobs(q)
}

func TestStatusOperationalInSyncConfigurationIsNotDataSuccess(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	sf := newStatusFake()
	deployStatusProject(t, p, sf.fakeLive)

	rep, err := StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	if !rep.Operational.Configuration.DefinitionInSync ||
		rep.Operational.Configuration.State != StatusInSync ||
		rep.Operational.Configuration.DeployedPipelines != 1 ||
		rep.Operational.Configuration.TotalPipelines != 1 {
		t.Fatalf("operational configuration = %+v", rep.Operational.Configuration)
	}
	if rep.Operational.Data.State != OperationalDataNoData ||
		rep.Operational.Data.PipelinesWithOutput != 0 ||
		rep.Operational.Data.PipelinesFailing != 0 {
		t.Fatalf("operational data = %+v, want no-data", rep.Operational.Data)
	}
	op := rep.Operational.Pipelines[0]
	if op.Name != "train" || !op.DefinitionSync.Deployed ||
		op.DefinitionSync.State != StatusInSync || op.DefinitionSync.Change != ActionNoop ||
		len(op.DefinitionSync.ChangedFields) != 0 {
		t.Fatalf("operational definition sync = %+v", op.DefinitionSync)
	}
	if !op.WorkersKnown || len(op.EligibleWorkers) != 0 || len(op.AvailableWorkers) != 0 {
		t.Fatalf("operational workers = %+v, want evaluated with no eligible/available workers", op)
	}
	if !op.Inputs.Known || !op.Inputs.Ready || op.Inputs.Total != 0 || op.Inputs.ReadyCount != 0 {
		t.Fatalf("operational inputs = %+v", op.Inputs)
	}
	if !op.LastRunKnown || op.LastRun != nil {
		t.Fatalf("operational last run = known=%t run=%+v, want known no runs", op.LastRunKnown, op.LastRun)
	}
	if !op.Output.Known || op.Output.Available || op.Output.Commit != "" {
		t.Fatalf("operational output = %+v, want known unavailable", op.Output)
	}
	if op.Promotion.Known || op.Promotion.Eligible {
		t.Fatalf("operational promotion = %+v, want unknown", op.Promotion)
	}
}

func TestStatusOperationalCompositionMatchesSourceEvidence(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	sf := newStatusFake()
	deployStatusProject(t, p, sf.fakeLive)

	quality := &client.JobQuality{State: client.QualityStatePassed, Policy: client.QualityPolicyFail, Passed: true}
	cur := sf.pipelines["train"]
	cur.Info.LastQuality = quality
	sf.pipelines["train"] = cur
	sf.explains["train"] = client.ExplainPipeline{
		Name:    "train",
		State:   "running",
		Ready:   false,
		Version: 1,
		Inputs: []client.ExplainPipelineInput{
			{Name: "raw_files", Key: "raw_files", Repo: "raw-data", Branch: "master", Status: "ready", Ready: true},
			{Name: "extra", Key: "extra", Repo: "raw-extra", Branch: "master", Status: "unfinished", Ready: false},
		},
		Workers:          []client.ExplainWorkerEval{},
		EligibleWorkers:  []string{"w-eligible"},
		AvailableWorkers: []string{},
		WaitingReasons:   []string{"unavailable worker: no ready host"},
	}
	sf.jobs = []client.Job{
		{ID: "j-success", Pipeline: "train", State: "success",
			Started: "2026-01-01T00:00:01Z", Finished: "2026-01-01T00:00:02Z",
			OutputCommit: "commit-1"},
		{ID: "j-fail", Pipeline: "train", State: "failure", Reason: "boom",
			Started: "2026-01-01T00:00:03Z", Finished: "2026-01-01T00:00:04Z",
			Outcome: &client.JobOutcome{Execution: "failed"}},
	}
	sf.jobExplains["j-success"] = client.ExplainJob{
		ID: "j-success", Pipeline: "train", State: "success",
		Assessment: &client.AssessmentSummary{
			Available:          true,
			ID:                 "assessment-1",
			AssessmentHash:     "hash-1",
			Classification:     "production_ready",
			ProductionEligible: true,
		},
	}
	sf.jobExplains["j-fail"] = client.ExplainJob{
		ID: "j-fail", Pipeline: "train", State: "failure", Outcome: "failed", Reason: "boom",
		Started: "2026-01-01T00:00:03Z", Finished: "2026-01-01T00:00:04Z",
	}

	rep, err := StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	if rep.Status != StatusFailed {
		t.Fatalf("status = %q, want failed (failed job exists)", rep.Status)
	}
	op := rep.Operational.Pipelines[0]
	if !op.WorkersKnown ||
		!reflect.DeepEqual(op.EligibleWorkers, []string{"w-eligible"}) ||
		len(op.AvailableWorkers) != 0 {
		t.Fatalf("operational workers = %+v", op)
	}
	if !op.Inputs.Known || op.Inputs.Ready || op.Inputs.Total != 2 || op.Inputs.ReadyCount != 1 ||
		len(op.Inputs.Items) != 2 || op.Inputs.Items[0].Name != "raw_files" || !op.Inputs.Items[0].Ready ||
		op.Inputs.Items[1].Status != "unfinished" || op.Inputs.Items[1].Ready {
		t.Fatalf("operational inputs = %+v", op.Inputs)
	}
	if op.Quality != quality || op.Quality.State != client.QualityStatePassed {
		t.Fatalf("operational quality = %+v, want same live quality %+v", op.Quality, quality)
	}
	wantRun := &OperationalLastRun{
		JobID: "j-fail", State: "failure", Outcome: "failed", Reason: "boom",
		Started: "2026-01-01T00:00:03Z", Finished: "2026-01-01T00:00:04Z",
	}
	if !op.LastRunKnown || !reflect.DeepEqual(op.LastRun, wantRun) {
		t.Fatalf("operational last run = known=%t %+v, want %+v", op.LastRunKnown, op.LastRun, wantRun)
	}
	if !op.Output.Known || !op.Output.Available || op.Output.Commit != "commit-1" ||
		op.Output.LastSuccessAt != "2026-01-01T00:00:02Z" {
		t.Fatalf("operational output = %+v", op.Output)
	}
	wantPromotion := OperationalPromotion{
		Known: true, Eligible: true, Classification: "production_ready",
		AssessmentID: "assessment-1", AssessmentHash: "hash-1",
	}
	if !reflect.DeepEqual(op.Promotion, wantPromotion) {
		t.Fatalf("operational promotion = %+v, want %+v", op.Promotion, wantPromotion)
	}
	if rep.Operational.Data.State != OperationalDataFailing ||
		rep.Operational.Data.PipelinesWithOutput != 1 ||
		rep.Operational.Data.PipelinesFailing != 1 {
		t.Fatalf("operational data = %+v, want failing with output", rep.Operational.Data)
	}
	if rep.Operational.Configuration.State != StatusInSync || !rep.Operational.Configuration.DefinitionInSync {
		t.Fatalf("operational configuration = %+v, want in-sync", rep.Operational.Configuration)
	}
}

func TestStatusOperationalUnknownEvidenceNotReportedAsSuccess(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	base := newStatusFake()
	deployStatusProject(t, p, base.fakeLive)
	sf := &statusErrorFake{
		statusFake:   base,
		explainErr:   errors.New("explain unavailable"),
		queryErrPipe: "train",
		queryErrOn:   true,
	}

	rep, err := StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	op := rep.Operational.Pipelines[0]
	if op.WorkersKnown || op.Inputs.Known {
		t.Fatalf("explain failure must leave workers/inputs unknown: %+v", op)
	}
	if op.Output.Known || op.Output.Available {
		t.Fatalf("output query failure must leave output unknown: %+v", op.Output)
	}
	if rep.Operational.Data.State != OperationalDataUnknown {
		t.Fatalf("operational data = %+v, want unknown", rep.Operational.Data)
	}
	if rep.Operational.Configuration.DefinitionInSync != true {
		t.Fatalf("operational configuration = %+v, want definition in sync", rep.Operational.Configuration)
	}
}
