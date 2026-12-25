package project

import (
	"fmt"
	"sort"

	"sandman/client"
)

// StatusClient is the read-only control-plane surface a project status view
// needs. Every method is a GET or bounded query; StatusLive never mutates
// server state.
type StatusClient interface {
	LiveClient
	Health() (client.HealthReport, error)
	QueryJobs(q client.JobQuery) (client.JobPage, error)
	ExplainPipeline(name string) (client.ExplainPipeline, error)
	ExplainJob(id string) (client.ExplainJob, error)
	ListTransactions() ([]client.Transaction, error)
}

// Overall project status values, in precedence order: a project that has
// failures reports failed even when it has also drifted.
const (
	StatusNotDeployed = "not-deployed"
	StatusInSync      = "in-sync"
	StatusDrifted     = "drifted"
	StatusFailed      = "failed"
)

const (
	statusMaxQueuedJobsPerPipeline = 20
	statusMaxQueuedListed          = 20
	statusMaxRecentFailuresPerPipe = 5
	statusMaxRecentFailuresListed  = 10
	statusMaxTransactionsListed    = 20
)

func statusFailedJobStates() []string { return []string{"failure", "failed"} }

// statusTerminalJobStates is the closed set of terminal states considered
// when selecting the newest run for operational status.
func statusTerminalJobStates() []string {
	return []string{"success", "failure", "failed", "killed", "cancelled", "skipped"}
}

// StatusReport is the stable result of `sandman status <project>`.
type StatusReport struct {
	File         string            `json:"file,omitempty"`
	Context      *ContextSummary   `json:"context,omitempty"`
	Project      string            `json:"project"`
	Status       string            `json:"status"`
	Operational  OperationalStatus `json:"operational"`
	Repos        []RepoStatus      `json:"repos"`
	Pipelines    []PipelineStatus  `json:"pipelines"`
	Drift        DriftReport       `json:"drift"`
	Jobs         JobReport         `json:"jobs"`
	Transactions TransactionReport `json:"transactions"`
	Warnings     []string          `json:"warnings,omitempty"`
}

// RepoStatus reports whether one declared repository exists live.
type RepoStatus struct {
	Name     string `json:"name"`
	Deployed bool   `json:"deployed"`
}

// PipelineStatus compares one declared pipeline with live state and reports
// its live health.
type PipelineStatus struct {
	Name           string         `json:"name"`
	Deployed       bool           `json:"deployed"`
	CurrentVersion int            `json:"currentVersion,omitempty"`
	NextVersion    int            `json:"nextVersion,omitempty"` // version after apply (current for noop)
	Change         string         `json:"change"`                // create | update | noop
	ChangedFields  []string       `json:"changedFields,omitempty"`
	Health         PipelineHealth `json:"health"`
}

// PipelineHealth is a bounded health summary from the control plane's
// explain-pipeline view (or the live pipeline record if explain is
// unavailable).
type PipelineHealth struct {
	State          string   `json:"state,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	Ready          bool     `json:"ready"`
	Stopped        bool     `json:"stopped"`
	LastSuccessAt  string   `json:"lastSuccessAt,omitempty"`
	Queued         int      `json:"queued"`
	Running        int      `json:"running"`
	Failed         int      `json:"failed"`
	WaitingReasons []string `json:"waitingReasons"`
	Hint           string   `json:"hint,omitempty"`
	// Quality is the pipeline's latest live quality-gate outcome when its
	// jobs declare a quality block (including quarantine destination or
	// failure reason). Historical/replay/backfill outcomes never appear.
	Quality *client.JobQuality `json:"quality,omitempty"`
}

// DriftReport summarizes local-vs-live differences. Changed is true when a
// new repository, a pipeline create/update, or a missing secret would be
// planned against the current state.
type DriftReport struct {
	Changed          bool     `json:"changed"`
	NewRepos         []string `json:"newRepos"`
	ChangedPipelines []string `json:"changedPipelines"`
	MissingSecrets   []string `json:"missingSecrets"`
}

// JobReport summarizes queued/running/failed work for declared deployed
// pipelines. Jobs are read through bounded indexed queries; lists are
// capped and Truncated notes when entries were omitted.
type JobReport struct {
	Queued         int               `json:"queued"`
	Running        int               `json:"running"`
	Failed         int               `json:"failed"`
	QueuedJobs     []QueuedJobStatus `json:"queuedJobs"`
	RecentFailures []FailedJobStatus `json:"recentFailures"`
	Truncated      bool              `json:"truncated,omitempty"`
}

// QueuedJobStatus is one bounded queued (or running) job entry.
type QueuedJobStatus struct {
	ID              string   `json:"id"`
	Pipeline        string   `json:"pipeline"`
	State           string   `json:"state"`
	Started         string   `json:"started,omitempty"`
	QueueAgeSeconds float64  `json:"queueAgeSeconds"`
	Blockers        []string `json:"blockers"`
	Hint            string   `json:"hint"`
}

// FailedJobStatus is one recent failure with its explain-derived reason and
// hints. The Hint names the read-only explain command for deeper context.
type FailedJobStatus struct {
	ID           string        `json:"id"`
	Pipeline     string        `json:"pipeline"`
	State        string        `json:"state"`
	Outcome      string        `json:"outcome,omitempty"`
	Reason       string        `json:"reason,omitempty"`
	Started      string        `json:"started,omitempty"`
	Finished     string        `json:"finished,omitempty"`
	Blockers     []string      `json:"blockers,omitempty"`
	FailedDatums []FailedDatum `json:"failedDatums,omitempty"`
	// Quality is the failed job's quality-gate outcome when its pipeline
	// declares a quality block (distinguishes failed/quarantined/
	// quarantine_failed and carries the quarantine commit evidence).
	Quality *client.JobQuality `json:"quality,omitempty"`
	Hint    string             `json:"hint"`
}

// FailedDatum is one failed datum reported by explain-job.
type FailedDatum struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Tries   int    `json:"tries"`
	Reason  string `json:"reason"`
}

// TransactionReport lists the transaction state observable for declared
// pipelines: open transactions with staged ops and the daemon's interrupted
// transaction ids. Completed transactions are removed by the control plane;
// deployed pipeline versions are the authoritative result of the last
// successful apply.
type TransactionReport struct {
	Open        []TransactionStatus `json:"open"`
	Interrupted []string            `json:"interrupted"`
	Truncated   bool                `json:"truncated,omitempty"`
}

// TransactionStatus is one open (or interrupted) transaction touching a
// declared pipeline, with its project-scoped staged operations.
type TransactionStatus struct {
	ID    string                `json:"id"`
	State string                `json:"state"` // open | interrupted
	Ops   []TransactionOpStatus `json:"ops"`
}

// TransactionOpStatus is one staged create/update operation.
type TransactionOpStatus struct {
	Kind     string `json:"kind"`
	Pipeline string `json:"pipeline"`
}

// StatusLive computes the project-scoped status report. It reads local
// validation/planning data and bounded live queries only; it never mutates
// server state.
func StatusLive(c StatusClient, p *Project, file string) (*StatusReport, error) {
	if p == nil {
		return nil, fmt.Errorf("status: nil project")
	}
	specs, err := p.ClientPipelines()
	if err != nil {
		return nil, fmt.Errorf("status: %w", err)
	}
	st, err := fetchState(c)
	if err != nil {
		return nil, fmt.Errorf("status: %w", err)
	}
	plan, err := buildPlan(p, specs, file, st)
	if err != nil {
		return nil, fmt.Errorf("status: %w", err)
	}
	health, err := c.Health()
	if err != nil {
		return nil, fmt.Errorf("status: health: %w", err)
	}

	report := &StatusReport{
		File:      file,
		Project:   p.Name,
		Repos:     []RepoStatus{},
		Pipelines: []PipelineStatus{},
		Drift: DriftReport{
			NewRepos:         append([]string{}, plan.NewRepos...),
			ChangedPipelines: []string{},
			MissingSecrets:   append([]string{}, plan.MissingSecrets...),
		},
		Jobs: JobReport{
			QueuedJobs:     []QueuedJobStatus{},
			RecentFailures: []FailedJobStatus{},
		},
		Transactions: TransactionReport{
			Open:        []TransactionStatus{},
			Interrupted: []string{},
		},
		Operational: OperationalStatus{
			Pipelines: []PipelineOperationalStatus{},
		},
	}
	if report.Drift.NewRepos == nil {
		report.Drift.NewRepos = []string{}
	}
	if report.Drift.MissingSecrets == nil {
		report.Drift.MissingSecrets = []string{}
	}

	livePipes := make(map[string]client.PipelineInfo, len(st.pipelines))
	for _, pi := range st.pipelines {
		livePipes[pi.Name] = pi
	}
	declaredPipes := make(map[string]bool, len(p.Pipelines))
	for _, pl := range p.Pipelines {
		declaredPipes[pl.Name] = true
	}

	anyDeployed := false
	for _, rc := range plan.RepoChanges {
		deployed := rc.Action != ActionCreate
		if deployed {
			anyDeployed = true
		}
		report.Repos = append(report.Repos, RepoStatus{Name: rc.Name, Deployed: deployed})
	}
	for _, ch := range plan.Pipelines {
		if ch.Action != ActionNoop {
			report.Drift.ChangedPipelines = append(report.Drift.ChangedPipelines, ch.Name)
		}
	}

	type failureCandidate struct {
		job client.Job
	}
	var failedCandidates []failureCandidate
	var queuedList []QueuedJobStatus
	queuedTotal := 0
	runningTotal := 0
	failedTotal := 0
	jobsTruncated := false
	healthStates := make(map[string]string, len(plan.Pipelines))

	for _, ch := range plan.Pipelines {
		live, exists := livePipes[ch.Name]
		if exists {
			anyDeployed = true
		}
		ps := PipelineStatus{
			Name:           ch.Name,
			Deployed:       exists,
			CurrentVersion: ch.CurrentVersion,
			NextVersion:    ch.Version,
			Change:         ch.Action,
			ChangedFields:  append([]string{}, ch.ChangedFields...),
			Health: PipelineHealth{
				WaitingReasons: []string{},
			},
		}
		op := PipelineOperationalStatus{
			Name:             ch.Name,
			DefinitionSync:   operationalDefinitionSync(exists, ch.Action, ch.ChangedFields),
			EligibleWorkers:  []string{},
			AvailableWorkers: []string{},
			Inputs: OperationalInputs{
				Items: []OperationalInput{},
			},
			Output:    OperationalOutput{},
			Promotion: OperationalPromotion{Note: "pipeline is not deployed"},
		}
		if !exists {
			report.Pipelines = append(report.Pipelines, ps)
			report.Operational.Pipelines = append(report.Operational.Pipelines, op)
			continue
		}
		ps.Health.Quality = live.LastQuality
		op.Quality = live.LastQuality

		// Pipeline health: explain-pipeline is bounded and carries
		// queued/running blockers; fall back to the live record if it is
		// unavailable.
		ex, exErr := c.ExplainPipeline(ch.Name)
		if exErr == nil {
			ps.Health.State = ex.State
			ps.Health.Reason = ex.Reason
			ps.Health.Ready = ex.Ready
			ps.Health.Stopped = ex.Stopped
			ps.Health.LastSuccessAt = ex.LastSuccessAt
			op.WorkersKnown = true
			op.EligibleWorkers = append([]string{}, ex.EligibleWorkers...)
			op.AvailableWorkers = append([]string{}, ex.AvailableWorkers...)
			if op.EligibleWorkers == nil {
				op.EligibleWorkers = []string{}
			}
			if op.AvailableWorkers == nil {
				op.AvailableWorkers = []string{}
			}
			op.Inputs = operationalInputs(ex.Inputs)
			ps.Health.WaitingReasons = append([]string{}, ex.WaitingReasons...)
			if ps.Health.WaitingReasons == nil {
				ps.Health.WaitingReasons = []string{}
			}
			ps.Health.Running = len(ex.RunningJobs)
			runningTotal += len(ex.RunningJobs)
			if ex.ScanTruncated {
				jobsTruncated = true
			}
			for _, qj := range ex.QueuedJobs {
				queuedList = append(queuedList, queuedJobStatus(qj, ch.Name))
			}
			if ex.State == "failure" || ex.State == "crashed" || !ex.Ready || len(ex.WaitingReasons) > 0 {
				ps.Health.Hint = "sandman explain pipeline " + ch.Name
			}
		} else {
			ps.Health.State = live.State
			ps.Health.Reason = live.Reason
			ps.Health.Stopped = live.Stopped
			report.Warnings = append(report.Warnings, fmt.Sprintf("explain pipeline %s: %v", ch.Name, exErr))
		}

		// Bounded indexed job query for queued work.
		qpage, err := c.QueryJobs(client.JobQuery{
			Pipeline: ch.Name,
			States:   []string{"queued"},
			Limit:    statusMaxQueuedJobsPerPipeline,
		})
		if err != nil {
			return nil, fmt.Errorf("status: query queued jobs for pipeline %q: %w", ch.Name, err)
		}
		ps.Health.Queued = qpage.Total
		queuedTotal += qpage.Total
		if len(ex.QueuedJobs) == 0 && len(qpage.Jobs) > 0 {
			for _, j := range qpage.Jobs {
				queuedList = append(queuedList, QueuedJobStatus{
					ID:       j.ID,
					Pipeline: ch.Name,
					State:    j.State,
					Started:  j.Started,
					Blockers: []string{},
					Hint:     "sandman explain job " + j.ID,
				})
			}
		}
		if qpage.Total > len(qpage.Jobs) && len(ex.QueuedJobs) == 0 {
			jobsTruncated = true
		}

		// Bounded indexed job query for recent failures.
		fpage, err := c.QueryJobs(client.JobQuery{
			Pipeline: ch.Name,
			States:   statusFailedJobStates(),
			Limit:    statusMaxRecentFailuresPerPipe,
		})
		if err != nil {
			return nil, fmt.Errorf("status: query failed jobs for pipeline %q: %w", ch.Name, err)
		}
		ps.Health.Failed = fpage.Total
		failedTotal += fpage.Total
		for _, j := range fpage.Jobs {
			if j.Pipeline == "" {
				j.Pipeline = ch.Name
			}
			failedCandidates = append(failedCandidates, failureCandidate{job: j})
		}
		if fpage.Total > len(fpage.Jobs) {
			jobsTruncated = true
		}

		// Operational last run: one bounded newest-terminal job query.
		op.LastRunKnown = true
		lpage, err := c.QueryJobs(client.JobQuery{
			Pipeline: ch.Name,
			States:   statusTerminalJobStates(),
			Limit:    1,
		})
		if err != nil {
			op.LastRunKnown = false
			report.Warnings = append(report.Warnings, fmt.Sprintf("query last run for pipeline %q: %v", ch.Name, err))
		} else if len(lpage.Jobs) > 0 {
			op.LastRun = operationalLastRun(lpage.Jobs[0])
		}

		// Operational output and promotion eligibility: one bounded newest
		// success job query; the promotion projection reuses explain-job's
		// existing assessment summary without re-evaluating rules.
		spage, err := c.QueryJobs(client.JobQuery{
			Pipeline: ch.Name,
			States:   []string{"success"},
			Limit:    1,
		})
		if err != nil {
			op.Output.Known = false
			op.Promotion = OperationalPromotion{Known: false, Note: "output evidence unavailable"}
			report.Warnings = append(report.Warnings, fmt.Sprintf("query output for pipeline %q: %v", ch.Name, err))
		} else {
			op.Output.Known = true
			if len(spage.Jobs) > 0 {
				sj := spage.Jobs[0]
				op.Output.LastSuccessAt = sj.Finished
				if sj.OutputCommit != "" {
					op.Output.Available = true
					op.Output.Commit = sj.OutputCommit
				}
				exJob, jerr := c.ExplainJob(sj.ID)
				if jerr != nil {
					op.Promotion = OperationalPromotion{Known: false, Note: "assessment unavailable"}
					report.Warnings = append(report.Warnings, fmt.Sprintf("explain job %s: %v", sj.ID, jerr))
				} else {
					op.Promotion = operationalPromotionFromAssessment(exJob.Assessment)
				}
			} else {
				op.Promotion = OperationalPromotion{Known: false, Note: "no successful output revision"}
			}
		}
		healthStates[ch.Name] = ps.Health.State
		report.Operational.Pipelines = append(report.Operational.Pipelines, op)
		report.Pipelines = append(report.Pipelines, ps)
	}

	// Keep queued jobs bounded and deterministic: oldest queue entries
	// first, then id.
	sort.Slice(queuedList, func(i, j int) bool {
		if queuedList[i].Started != queuedList[j].Started {
			return queuedList[i].Started < queuedList[j].Started
		}
		return queuedList[i].ID < queuedList[j].ID
	})
	if len(queuedList) > statusMaxQueuedListed {
		queuedList = queuedList[:statusMaxQueuedListed]
		jobsTruncated = true
	}
	if queuedTotal > len(queuedList) {
		jobsTruncated = true
	}

	// Recent failures: newest first across declared pipelines, bounded
	// explain-job calls for the top entries.
	sort.Slice(failedCandidates, func(i, j int) bool {
		ai := failedCandidates[i].job
		aj := failedCandidates[j].job
		ki := ai.Finished
		if ki == "" {
			ki = ai.Started
		}
		kj := aj.Finished
		if kj == "" {
			kj = aj.Started
		}
		if ki != kj {
			return ki > kj
		}
		if ai.Started != aj.Started {
			return ai.Started > aj.Started
		}
		return ai.ID < aj.ID
	})
	if len(failedCandidates) > statusMaxRecentFailuresListed {
		failedCandidates = failedCandidates[:statusMaxRecentFailuresListed]
	}
	if failedTotal > len(failedCandidates) {
		jobsTruncated = true
	}
	recentFailures := make([]FailedJobStatus, 0, len(failedCandidates))
	for _, fc := range failedCandidates {
		job := fc.job
		fj := FailedJobStatus{
			ID:       job.ID,
			Pipeline: job.Pipeline,
			State:    job.State,
			Reason:   job.Reason,
			Started:  job.Started,
			Finished: job.Finished,
			Quality:  job.Quality,
			Hint:     "sandman explain job " + job.ID,
		}
		ex, exErr := c.ExplainJob(job.ID)
		if exErr == nil {
			if ex.Outcome != "" {
				fj.Outcome = ex.Outcome
			}
			if ex.Reason != "" {
				fj.Reason = ex.Reason
			}
			if ex.Started != "" {
				fj.Started = ex.Started
			}
			if ex.Finished != "" {
				fj.Finished = ex.Finished
			}
			fj.Blockers = append([]string{}, ex.Blockers...)
			for _, fd := range ex.Attempts.FailedDatums {
				fj.FailedDatums = append(fj.FailedDatums, FailedDatum{
					ID:      fd.ID,
					Outcome: fd.Outcome,
					Tries:   fd.Tries,
					Reason:  fd.Reason,
				})
			}
			if fj.Reason == "" && len(fj.FailedDatums) > 0 {
				fj.Reason = fj.FailedDatums[0].Reason
			}
		} else {
			report.Warnings = append(report.Warnings, fmt.Sprintf("explain job %s: %v", job.ID, exErr))
		}
		recentFailures = append(recentFailures, fj)
	}

	report.Jobs = JobReport{
		Queued:         queuedTotal,
		Running:        runningTotal,
		Failed:         failedTotal,
		QueuedJobs:     queuedList,
		RecentFailures: recentFailures,
		Truncated:      jobsTruncated,
	}
	if report.Jobs.QueuedJobs == nil {
		report.Jobs.QueuedJobs = []QueuedJobStatus{}
	}
	if report.Jobs.RecentFailures == nil {
		report.Jobs.RecentFailures = []FailedJobStatus{}
	}

	// Transaction state: open transactions touching declared pipelines plus
	// interrupted transaction ids reported by health.
	interrupted := make(map[string]bool, len(health.InterruptedTransactionIDs))
	for _, id := range health.InterruptedTransactionIDs {
		interrupted[id] = true
		report.Transactions.Interrupted = append(report.Transactions.Interrupted, id)
	}
	sort.Strings(report.Transactions.Interrupted)
	txs, err := c.ListTransactions()
	if err != nil {
		return nil, fmt.Errorf("status: list transactions: %w", err)
	}
	sort.Slice(txs, func(i, j int) bool { return txs[i].ID < txs[j].ID })
	projectInterrupted := false
	for _, tx := range txs {
		ops := []TransactionOpStatus{}
		for _, op := range tx.Ops {
			if !declaredPipes[op.Pipeline] {
				continue
			}
			ops = append(ops, TransactionOpStatus{Kind: op.Kind, Pipeline: op.Pipeline})
		}
		if len(ops) == 0 {
			continue
		}
		if len(report.Transactions.Open) >= statusMaxTransactionsListed {
			report.Transactions.Truncated = true
			break
		}
		state := "open"
		if interrupted[tx.ID] {
			state = "interrupted"
			projectInterrupted = true
		}
		report.Transactions.Open = append(report.Transactions.Open, TransactionStatus{
			ID:    tx.ID,
			State: state,
			Ops:   ops,
		})
	}

	report.Drift.Changed = len(report.Drift.NewRepos) > 0 ||
		len(report.Drift.ChangedPipelines) > 0 ||
		len(report.Drift.MissingSecrets) > 0

	failed := projectsFailed(report, projectInterrupted)
	switch {
	case failed:
		report.Status = StatusFailed
	case !anyDeployed:
		report.Status = StatusNotDeployed
	case report.Drift.Changed:
		report.Status = StatusDrifted
	default:
		report.Status = StatusInSync
	}

	opState := OperationalDefinitionInSync
	switch {
	case !anyDeployed:
		opState = OperationalDefinitionNotDeployed
	case report.Drift.Changed:
		opState = OperationalDefinitionDrifted
	}
	opState, inSync := operationalConfigurationState(opState)
	deployedPipes := 0
	for _, op := range report.Operational.Pipelines {
		if op.DefinitionSync.Deployed {
			deployedPipes++
		}
	}
	report.Operational.Configuration = OperationalConfiguration{
		State:             opState,
		DefinitionInSync:  inSync,
		DeployedPipelines: deployedPipes,
		TotalPipelines:    len(report.Operational.Pipelines),
	}
	report.Operational.Data = operationalDataState(report.Operational.Pipelines, healthStates, len(plan.Pipelines))
	return report, nil
}

func queuedJobStatus(qj client.ExplainQueuedJob, pipeline string) QueuedJobStatus {
	if qj.Pipeline == "" {
		qj.Pipeline = pipeline
	}
	blockers := append([]string{}, qj.Blockers...)
	if blockers == nil {
		blockers = []string{}
	}
	return QueuedJobStatus{
		ID:              qj.ID,
		Pipeline:        qj.Pipeline,
		State:           qj.State,
		Started:         qj.Started,
		QueueAgeSeconds: qj.QueueAgeSeconds,
		Blockers:        blockers,
		Hint:            "sandman explain job " + qj.ID,
	}
}

func projectsFailed(r *StatusReport, interrupted bool) bool {
	if interrupted || r.Jobs.Failed > 0 {
		return true
	}
	for _, ps := range r.Pipelines {
		if ps.Health.State == "failure" || ps.Health.State == "crashed" {
			return true
		}
	}
	return false
}
