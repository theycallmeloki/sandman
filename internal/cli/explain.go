package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

// newExplainCmd is the `sandman explain` verb: human diagnostics and the
// stable --json model for one pipeline, job, commit, worker, or revision.
func newExplainCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "explain",
		Short: "explain why a pipeline, job, commit, worker, or revision is (not) running",
	}

	pipeline := &cobra.Command{
		Use:           "pipeline <name>",
		Short:         "explain a pipeline's state, inputs, placement, and queued work",
		Args:          jsonArgs(&explainJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			cc := commandClientForContext(c, explainJSON)
			if cc == nil {
				return
			}
			report, err := cc.ExplainPipeline(args[0])
			if err != nil {
				abortProductErr(c, "explain pipeline", err, "", explainJSON)
				return
			}
			if explainJSON {
				emitExplainJSON(c, report)
				return
			}
			printExplainPipeline(c.OutOrStdout(), report)
		},
	}
	pipeline.Flags().BoolVar(&explainJSON, "json", false, "emit JSON")
	attachProjectContextFlags(pipeline)
	productFlagErrors(pipeline, &explainJSON)
	cmd.AddCommand(pipeline)

	job := &cobra.Command{
		Use:           "job <id>",
		Short:         "explain one job's bindings, attempts, blockers, and bounded logs",
		Args:          jsonArgs(&explainJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			cc := commandClientForContext(c, explainJSON)
			if cc == nil {
				return
			}
			report, err := cc.ExplainJob(args[0])
			if err != nil {
				abortProductErr(c, "explain job", err, "", explainJSON)
				return
			}
			report.Recovery = supportedRecoverySummary(report.Recovery)
			report.Incremental = supportedJobIncremental(report.Incremental)
			if explainJSON {
				emitExplainJSON(c, report)
				return
			}
			printExplainJob(c.OutOrStdout(), report)
		},
	}
	job.Flags().BoolVar(&explainJSON, "json", false, "emit JSON")
	attachProjectContextFlags(job)
	productFlagErrors(job, &explainJSON)
	cmd.AddCommand(job)

	commit := &cobra.Command{
		Use:           "commit <id>",
		Short:         "explain one commit's branches, changes, deliveries, and downstream jobs",
		Args:          jsonArgs(&explainJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			cc := commandClientForContext(c, explainJSON)
			if cc == nil {
				return
			}
			report, err := cc.ExplainCommit(args[0])
			if err != nil {
				abortProductErr(c, "explain commit", err, "", explainJSON)
				return
			}
			if explainJSON {
				emitExplainJSON(c, report)
				return
			}
			printExplainCommit(c.OutOrStdout(), report)
		},
	}
	commit.Flags().BoolVar(&explainJSON, "json", false, "emit JSON")
	attachProjectContextFlags(commit)
	productFlagErrors(commit, &explainJSON)
	cmd.AddCommand(commit)

	worker := &cobra.Command{
		Use:           "worker <name>",
		Short:         "explain a worker's heartbeat, capacity, running/queued work, and placement reasons",
		Args:          jsonArgs(&explainJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			cc := commandClientForContext(c, explainJSON)
			if cc == nil {
				return
			}
			report, err := cc.ExplainWorker(args[0])
			if err != nil {
				abortProductErr(c, "explain worker", err, "", explainJSON)
				return
			}
			if explainJSON {
				emitExplainJSON(c, report)
				return
			}
			printExplainWorker(c.OutOrStdout(), report)
		},
	}
	worker.Flags().BoolVar(&explainJSON, "json", false, "emit JSON")
	attachProjectContextFlags(worker)
	productFlagErrors(worker, &explainJSON)
	cmd.AddCommand(worker)

	cmd.AddCommand(newExplainPlacementCmd())
	cmd.AddCommand(newExplainRevisionCmd())

	return cmd
}

// explainJSON is bound by each explain subcommand's local --json flag; one
// command executes per run, matching the CLI's shared-flag pattern.
var explainJSON bool

func emitExplainJSON(c *cobra.Command, v any) {
	if err := writeVersionedJSON(c.OutOrStdout(), ExplainSchemaVersion, v); err != nil {
		abortProduct(c, explainJSON, ErrorCodeOperation, 1, 0, "explain: encode JSON report: "+err.Error())
	}
}

// explainPrintln writes one line through fmt.Fprintf (the project's
// response-write errcheck exclusion) so human output stays terse.
func explainPrintln(w io.Writer, args ...any) {
	fmt.Fprintf(w, "%s\n", fmt.Sprint(args...))
}

func explainList(values []string) string {
	if len(values) == 0 {
		return "(none)"
	}
	return strings.Join(values, ", ")
}

func printExplainPipeline(w io.Writer, r client.ExplainPipeline) {
	fmt.Fprintf(w, "pipeline %s\n", r.Name)
	fmt.Fprintf(w, "  state: %s\n", r.State)
	if r.Reason != "" {
		fmt.Fprintf(w, "  reason: %s\n", r.Reason)
	}
	fmt.Fprintf(w, "  stopped: %t\n", r.Stopped)
	fmt.Fprintf(w, "  version: %d (%s)\n", r.Version, r.VersionRef)
	if r.SpecCommit != "" {
		fmt.Fprintf(w, "  spec commit: %s\n", r.SpecCommit)
	}
	if r.LastSuccessAt != "" {
		fmt.Fprintf(w, "  last success: %s\n", r.LastSuccessAt)
	} else {
		explainPrintln(w, "  last success: (never)")
	}
	fmt.Fprintf(w, "  ready: %t\n", r.Ready)
	fmt.Fprintf(w, "  placement: label=%q cpuRequest=%g cpuLimit=%g memoryRequest=%q memoryLimit=%q gpuPerDatum=%d gpuRequest=%d parallelism=%d\n",
		r.Placement.Label, r.Placement.CPURequest, r.Placement.CPULimit,
		r.Placement.MemoryRequest, r.Placement.MemoryLimit,
		r.Placement.GPUPerDatum, r.Placement.GPURequest, r.Placement.Parallelism)
	fmt.Fprintf(w, "  eligible workers: %s\n", explainList(r.EligibleWorkers))
	fmt.Fprintf(w, "  available workers: %s\n", explainList(r.AvailableWorkers))
	if len(r.Workers) > 0 {
		explainPrintln(w, "  workers:")
		for _, wk := range r.Workers {
			line := fmt.Sprintf("    - %s state=%s eligible=%t available=%t gpus=%d free=%d",
				wk.Name, wk.State, wk.Eligible, wk.Available, wk.AdvertisedGPUs, wk.FreeGPUs)
			if wk.Disabled {
				line += " disabled=true"
			}
			if wk.Drained {
				line += " drained=true"
			}
			if wk.Reason != "" {
				line += " reason=" + wk.Reason
			}
			explainPrintln(w, line)
		}
	}
	if len(r.Inputs) == 0 {
		explainPrintln(w, "  inputs: (none)")
	} else {
		explainPrintln(w, "  inputs:")
		for _, in := range r.Inputs {
			line := fmt.Sprintf("    - %s %s@%s status=%s ready=%t", in.Key, in.Repo, in.Branch, in.Status, in.Ready)
			if in.LatestCommit != "" {
				line += " latest=" + in.LatestCommit
			}
			if in.HeadCommit != "" && in.HeadCommit != in.LatestCommit {
				line += " head=" + in.HeadCommit
			}
			if in.Detail != "" {
				line += " detail=" + in.Detail
			}
			explainPrintln(w, line)
		}
	}
	fmt.Fprintf(w, "  queued jobs: %d (oldest queue age %.3fs)\n", len(r.QueuedJobs), r.OldestQueueAgeSeconds)
	for _, q := range r.QueuedJobs {
		fmt.Fprintf(w, "    - %s state=%s age=%.3fs blockers=%s\n", q.ID, q.State, q.QueueAgeSeconds, explainList(q.Blockers))
	}
	if len(r.RunningJobs) > 0 {
		fmt.Fprintf(w, "  running jobs: %d\n", len(r.RunningJobs))
		for _, q := range r.RunningJobs {
			fmt.Fprintf(w, "    - %s state=%s age=%.3fs\n", q.ID, q.State, q.QueueAgeSeconds)
		}
	}
	if len(r.WaitingReasons) > 0 {
		explainPrintln(w, "  waiting reasons:")
		for _, reason := range r.WaitingReasons {
			fmt.Fprintf(w, "    - %s\n", reason)
		}
	}
	if r.ScanTruncated {
		explainPrintln(w, "  note: job scan was bounded; results may be truncated")
	}
}

func explainDigest(d *string) string {
	if d == nil {
		return "unknown"
	}
	return *d
}

// assessmentSummaryText renders one revision-assessment summary line shared
// by explain and job inspection. It is intentionally bounded: identity,
// classification, eligibility, and reason/warning codes only.
func assessmentSummaryText(s *client.AssessmentSummary) string {
	if s == nil {
		return "not available (job is not terminal)"
	}
	out := fmt.Sprintf("origin=%s persisted=%t available=%t rulesVersion=%d",
		s.Origin, s.Persisted, s.Available, s.RulesVersion)
	if s.ID != "" {
		out += " id=" + s.ID
	}
	if s.AssessmentHash != "" {
		out += " hash=" + s.AssessmentHash
	}
	if s.Classification != "" {
		out += " classification=" + s.Classification
	}
	out += fmt.Sprintf(" productionEligible=%t", s.ProductionEligible)
	return out
}

func assessmentReasonsText(reasons []client.AssessmentReason) string {
	parts := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		part := reason.Code
		if reason.Message != "" {
			part += ": " + reason.Message
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

func assessmentWarningsText(warnings []client.AssessmentWarning) string {
	parts := make([]string, 0, len(warnings))
	for _, warning := range warnings {
		part := warning.Code
		if warning.Message != "" {
			part += ": " + warning.Message
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

func printExplainAssessment(w io.Writer, s *client.AssessmentSummary) {
	if s == nil {
		return
	}
	fmt.Fprintf(w, "  assessment: %s\n", assessmentSummaryText(s))
	for _, reason := range s.Reasons {
		line := fmt.Sprintf("    - reason %s blocking=%t", reason.Code, reason.Blocking)
		if reason.Message != "" {
			line += ": " + reason.Message
		}
		explainPrintln(w, line)
	}
	for _, warning := range s.Warnings {
		line := fmt.Sprintf("    - warning %s", warning.Code)
		if warning.Message != "" {
			line += ": " + warning.Message
		}
		explainPrintln(w, line)
	}
}

func dispositionDigestList(d client.DispositionDigestSummary) string {
	names := make([]string, 0, 9)
	if d.Commit {
		names = append(names, "commit")
	}
	if d.Job {
		names = append(names, "job")
	}
	if d.Manifest {
		names = append(names, "manifest")
	}
	if d.QualityReport {
		names = append(names, "qualityReport")
	}
	if d.ProtectedMirror {
		names = append(names, "protectedMirror")
	}
	if d.Assessment {
		names = append(names, "assessment")
	}
	if d.PipelineVersion {
		names = append(names, "pipelineVersion")
	}
	if d.ArtifactManifest {
		names = append(names, "artifactManifest")
	}
	if d.Bindings {
		names = append(names, "bindings")
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ",")
}

func dispositionSummaryText(s *client.DispositionSummary) string {
	if s == nil {
		return "not available"
	}
	out := fmt.Sprintf("origin=%s available=%t persisted=%t required=%t",
		s.Origin, s.Available, s.Persisted, s.Required)
	if s.ID != "" {
		out += " id=" + s.ID
	}
	if s.DispositionHash != "" {
		out += " hash=" + s.DispositionHash
	}
	if s.Ownership != "" {
		out += " ownership=" + s.Ownership
	}
	if s.Completeness != "" {
		out += " completeness=" + s.Completeness
	}
	if s.State != "" {
		out += " state=" + s.State
	}
	if s.Outcome != "" {
		out += " outcome=" + s.Outcome
	}
	if s.Source != "" {
		out += " source=" + s.Source
	}
	if s.ProducerJobID != "" {
		out += " producerJobId=" + s.ProducerJobID
	}
	if s.ProducerKind != "" {
		out += " producerKind=" + s.ProducerKind
	}
	if s.Pipeline != "" {
		out += " pipeline=" + s.Pipeline
	}
	if s.PipelineVersion != 0 {
		out += fmt.Sprintf(" pipelineVersion=%d", s.PipelineVersion)
	}
	if s.ManualRun {
		out += " manualRun=true"
	}
	if s.Reason.Code != "" {
		out += " reason=" + s.Reason.Code
	}
	if len(s.BlockingReasons) == 0 {
		out += " blocking=none"
	} else {
		out += " blocking=" + strings.Join(s.BlockingReasons, ",")
	}
	if s.PublicationOutcome != "" || s.OutputCommitLifecycle != "" {
		out += fmt.Sprintf(" publication=%s/%s", s.PublicationOutcome, s.OutputCommitLifecycle)
	}
	if s.QualityEvidenceState != "" {
		out += " quality=" + s.QualityEvidenceState
	}
	out += " digests=" + dispositionDigestList(s.Digests)
	if s.RecordedAt != "" {
		out += " recordedAt=" + s.RecordedAt
	}
	if s.ProducerCount > 1 {
		out += fmt.Sprintf(" producers=%d", s.ProducerCount)
	}
	if len(s.Issues) > 0 {
		out += fmt.Sprintf(" issues=%d", len(s.Issues))
	}
	return out
}

func dispositionIssuesText(issues []client.DispositionIssue) string {
	parts := make([]string, 0, len(issues))
	for _, issue := range issues {
		part := issue.Code
		if issue.ProducerJobID != "" {
			part = issue.ProducerJobID + ":" + part
		}
		if issue.Message != "" {
			part += ": " + issue.Message
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

func printExplainDisposition(w io.Writer, s *client.DispositionSummary) {
	if s == nil {
		return
	}
	fmt.Fprintf(w, "  disposition: %s\n", redactText(dispositionSummaryText(s)))
	if s.Reason.Message != "" {
		explainPrintln(w, redactText("    - reason "+s.Reason.Code+": "+s.Reason.Message))
	}
	for _, issue := range s.Issues {
		line := "    - issue " + issue.Code
		if issue.ProducerJobID != "" {
			line += " producer=" + issue.ProducerJobID
		}
		if issue.Message != "" {
			line += ": " + issue.Message
		}
		explainPrintln(w, redactText(line))
	}
}

func printExplainJob(w io.Writer, r client.ExplainJob) {
	fmt.Fprintf(w, "job %s\n", r.ID)
	fmt.Fprintf(w, "  pipeline: %s version=%d (%s)\n", r.Pipeline, r.PipelineVersion, r.PipelineVersionRef)
	fmt.Fprintf(w, "  state: %s (outcome=%s)\n", r.State, r.Outcome)
	if r.Reason != "" {
		fmt.Fprintf(w, "  reason: %s\n", r.Reason)
	}
	printExplainAssessment(w, r.Assessment)
	printExplainDisposition(w, r.Disposition)
	printRecoverySummary(w, r.Recovery)
	printJobIncremental(w, r.Incremental)
	fmt.Fprintf(w, "  image: %q digest=%s\n", r.Image, explainDigest(r.ImageDigest))
	if r.ExecutionPlan != nil {
		fmt.Fprintf(w, "  execution plan: hash=%s mode=%s outputBranch=%s cachePolicy=%s transformHash=%s\n",
			r.ExecutionPlan.Hash, r.ExecutionPlan.Mode, r.ExecutionPlan.OutputBranch,
			r.ExecutionPlan.CachePolicy, r.ExecutionPlan.TransformHash)
	} else if r.ExecutionPlanHash != "" {
		fmt.Fprintf(w, "  execution plan: hash=%s\n", r.ExecutionPlanHash)
	}
	if r.PlanComparison != nil {
		fmt.Fprintf(w, "  plan comparison: matches=%t mismatches=%d\n", r.PlanComparison.Matches, len(r.PlanComparison.Mismatches))
		for _, m := range r.PlanComparison.Mismatches {
			fmt.Fprintf(w, "    - %s plan=%q manifest=%q\n", m.Field, m.Plan, m.Manifest)
		}
	}
	if r.WorkerKnown {
		fmt.Fprintf(w, "  worker: %s\n", r.Worker)
	} else {
		explainPrintln(w, "  worker: (not selected/unknown)")
	}
	if len(r.GPUs) > 0 {
		fmt.Fprintf(w, "  gpus: %v\n", r.GPUs)
	}
	fmt.Fprintf(w, "  queue age: %.3fs\n", r.QueueAgeSeconds)
	fmt.Fprintf(w, "  run duration: %.3fs\n", r.RunDurationSeconds)
	fmt.Fprintf(w, "  started: %s\n", r.Started)
	if r.ExecutionStarted != "" {
		fmt.Fprintf(w, "  execution started: %s\n", r.ExecutionStarted)
	}
	if r.Finished != "" {
		fmt.Fprintf(w, "  finished: %s\n", r.Finished)
	}
	fmt.Fprintf(w, "  terminal: %t\n", r.Terminal)
	if r.OutputCommit != "" {
		fmt.Fprintf(w, "  output commit: %s\n", r.OutputCommit)
	}
	if r.StatsCommit != "" {
		fmt.Fprintf(w, "  stats commit: %s\n", r.StatsCommit)
	}
	if len(r.InputBindings) == 0 {
		explainPrintln(w, "  input bindings: (none)")
	} else {
		explainPrintln(w, "  input bindings:")
		for _, b := range r.InputBindings {
			line := fmt.Sprintf("    - %s %s@%s commit=%s ready=%t", b.Key, b.Repo, b.Branch, b.Commit, b.CommitReady)
			if b.CommitReason != "" {
				line += " reason=" + b.CommitReason
			}
			explainPrintln(w, line)
		}
	}
	if len(r.Dependencies) > 0 {
		explainPrintln(w, "  dependencies:")
		for _, dep := range r.Dependencies {
			line := fmt.Sprintf("    - %s commit=%s state=%s", dep.Key, dep.Commit, dep.State)
			if dep.ProducerJob != "" {
				line += " producer=" + dep.ProducerJob
			}
			if dep.Blocker != "" {
				line += " blocker=" + dep.Blocker
			}
			explainPrintln(w, line)
		}
	}
	if len(r.Blockers) > 0 {
		explainPrintln(w, "  blockers:")
		for _, b := range r.Blockers {
			fmt.Fprintf(w, "    - %s\n", b)
		}
	}
	a := r.Attempts
	fmt.Fprintf(w, "  attempts: datums=%d succeeded=%d recovered=%d failed=%d skipped=%d retried=%d maxTries=%d\n",
		a.DatumCount, a.Succeeded, a.Recovered, a.Failed, a.Skipped, a.Retried, a.MaxTries)
	for _, fd := range a.FailedDatums {
		fmt.Fprintf(w, "    - datum %s outcome=%s tries=%d reason=%s\n", fd.ID, fd.Outcome, fd.Tries, fd.Reason)
	}
	if len(r.DatumResults) == 0 {
		explainPrintln(w, "  datum results: (none)")
	} else {
		fmt.Fprintf(w, "  datum results: %d\n", len(r.DatumResults))
		for _, dr := range r.DatumResults {
			line := fmt.Sprintf("    - %s outcome=%s", dr.DatumID, dr.Outcome)
			if dr.OutputCommit != "" {
				line += " outputCommit=" + dr.OutputCommit
			}
			if dr.CarriedFromJob != "" {
				line += " carriedFrom=" + dr.CarriedFromJob
				if dr.CarriedFromOutputCommit != "" {
					line += "@" + dr.CarriedFromOutputCommit
				}
			}
			if len(dr.OutputFiles) > 0 {
				line += fmt.Sprintf(" outputs=%d", len(dr.OutputFiles))
				for _, f := range dr.OutputFiles {
					line += fmt.Sprintf(" [%s hash=%s size=%d]", f.Path, f.Hash, f.Size)
				}
			}
			explainPrintln(w, line)
		}
	}
	fmt.Fprintf(w, "  logs: %d line(s), %d byte(s), file=%d bytes, maxLines=%d maxBytes=%d truncated=%t\n",
		r.Logs.LineCount, r.Logs.ByteCount, r.Logs.FileBytes, r.Logs.MaxLines, r.Logs.MaxBytes, r.Logs.Truncated)
	for _, line := range r.Logs.Lines {
		fmt.Fprintf(w, "    %s\n", line)
	}
	fmt.Fprintf(w, "  links: pipeline=%s version=%s output=%s inputCommits=%s\n",
		r.Links.Pipeline, r.Links.PipelineVersion, r.Links.OutputCommit, explainList(r.Links.InputCommits))
}

func printExplainCommit(w io.Writer, r client.ExplainCommit) {
	fmt.Fprintf(w, "commit %s\n", r.ID)
	fmt.Fprintf(w, "  repo: %s branch: %s branches: %s\n", r.Repo, r.Branch, explainList(r.Branches))
	if r.Parent != "" {
		fmt.Fprintf(w, "  parent: %s (exists=%t)\n", r.Parent, r.ParentExists)
	} else {
		explainPrintln(w, "  parent: (none)")
	}
	if r.Open {
		fmt.Fprintf(w, "  state: open (unfinished)\n")
	} else {
		fmt.Fprintf(w, "  state: finished\n")
	}
	printExplainAssessment(w, r.Assessment)
	printExplainDisposition(w, r.Disposition)
	fmt.Fprintf(w, "  created: %s (age %.3fs)\n", r.CreatedAt, r.AgeSeconds)
	if r.Description != "" {
		fmt.Fprintf(w, "  description: %s\n", r.Description)
	}
	if r.Empty {
		explainPrintln(w, "  empty: true")
	}
	if r.Orphaned {
		explainPrintln(w, "  orphaned: true")
	}
	if r.Stale {
		fmt.Fprintf(w, "  stale: true (%s)\n", explainList(r.StaleReasons))
	}
	ch := r.Changes
	fmt.Fprintf(w, "  changes: total=%d added=%d modified=%d deleted=%d truncated=%t\n",
		ch.Total, ch.Added, ch.Modified, ch.Deleted, ch.Truncated)
	for _, f := range ch.Files {
		fmt.Fprintf(w, "    - %s %s (%d bytes)\n", f.Change, f.Path, f.Size)
	}
	fmt.Fprintf(w, "  publication: status=%s pending=%t stuck=%t\n",
		r.Publication.Status, r.Publication.Pending, r.Publication.Stuck)
	for _, dl := range r.Deliveries {
		fmt.Fprintf(w, "    - branch=%s state=%s notify=%t pending=%t stuck=%t key=%s\n",
			dl.Branch, dl.State, dl.Notify, dl.Pending, dl.Stuck, dl.Key)
		for _, sub := range dl.Subscribers {
			line := fmt.Sprintf("      * %s state=%s attempts=%d", sub.Pipeline, sub.State, sub.Attempts)
			if sub.JobID != "" {
				line += " job=" + sub.JobID
			}
			if sub.LastError != "" {
				line += " error=" + sub.LastError
			}
			if sub.Reason != "" {
				line += " reason=" + sub.Reason
			}
			explainPrintln(w, line)
		}
	}
	for _, f := range r.Publication.SubscriberFailures {
		fmt.Fprintf(w, "  subscriber failure: %s\n", f)
	}
	fmt.Fprintf(w, "  downstream jobs: %d\n", r.DownstreamJobCount)
	for _, j := range r.DownstreamJobs {
		fmt.Fprintf(w, "    - %s pipeline=%s state=%s", j.ID, j.Pipeline, j.State)
		if j.OutputCommit != "" {
			fmt.Fprintf(w, " output=%s", j.OutputCommit)
		}
		if j.Reason != "" {
			fmt.Fprintf(w, " reason=%s", j.Reason)
		}
		explainPrintln(w)
	}
	if r.ProducerJob != "" {
		fmt.Fprintf(w, "  producer job: %s\n", r.ProducerJob)
	}
	fmt.Fprintf(w, "  provenance: %d commit(s)\n", r.ProvenanceCount)
	for _, p := range r.Provenance {
		fmt.Fprintf(w, "    - %s\n", p)
	}
	if len(r.Warnings) > 0 {
		explainPrintln(w, "  warnings:")
		for _, warning := range r.Warnings {
			fmt.Fprintf(w, "    - %s\n", warning)
		}
	}
	if r.ScanTruncated {
		explainPrintln(w, "  note: job scan was bounded; results may be truncated")
	}
}

func printExplainWorker(w io.Writer, r client.ExplainWorker) {
	fmt.Fprintf(w, "worker %s\n", r.Name)
	fmt.Fprintf(w, "  state: %s (found=%t)\n", r.State, r.Found)
	if r.Disabled || r.Drained {
		fmt.Fprintf(w, "  administrative: disabled=%t drained=%t\n", r.Disabled, r.Drained)
	}
	if r.Address != "" {
		fmt.Fprintf(w, "  address: %s\n", r.Address)
	}
	if r.Heartbeat != "" {
		fmt.Fprintf(w, "  heartbeat: %s (age %.3fs)\n", r.Heartbeat, r.HeartbeatAgeSeconds)
	} else {
		explainPrintln(w, "  heartbeat: (none)")
	}
	if r.Version != "" || r.DockerVersion != "" {
		fmt.Fprintf(w, "  version: %s docker: %s\n", r.Version, r.DockerVersion)
	}
	fmt.Fprintf(w, "  labels: %s\n", explainList(r.Labels))
	fmt.Fprintf(w, "  capacity: gpus=%d freeGPUs=%d gpuMemoryMiB=%d\n",
		r.Capacity.GPUs, r.Capacity.FreeGPUs, r.Capacity.GPUMemoryMiB)
	for _, g := range r.Capacity.GPUDevices {
		fmt.Fprintf(w, "    - gpu %d %s memoryMiB=%d busy=%t\n", g.Index, g.Name, g.MemoryMiB, g.Busy)
	}
	if len(r.RunningJobs) == 0 {
		explainPrintln(w, "  running jobs: (none)")
	} else {
		fmt.Fprintf(w, "  running jobs: %d\n", len(r.RunningJobs))
		for _, j := range r.RunningJobs {
			fmt.Fprintf(w, "    - %s pipeline=%s state=%s age=%.3fs gpus=%v\n",
				j.ID, j.Pipeline, j.State, j.QueueAgeSeconds, j.GPUs)
		}
	}
	if len(r.QueuedJobs) == 0 {
		explainPrintln(w, "  queued jobs: (none)")
	} else {
		fmt.Fprintf(w, "  queued jobs: %d\n", len(r.QueuedJobs))
		for _, j := range r.QueuedJobs {
			fmt.Fprintf(w, "    - %s pipeline=%s age=%.3fs placement=%q gpuRequest=%d schedulable=%t",
				j.ID, j.Pipeline, j.QueueAgeSeconds, j.Placement, j.GPURequest, j.Schedulable)
			if len(j.Reasons) > 0 {
				fmt.Fprintf(w, " reasons=%s", explainList(j.Reasons))
			}
			explainPrintln(w)
		}
	}
	if len(r.RecentFailures) == 0 {
		explainPrintln(w, "  recent failures: (none)")
	} else {
		fmt.Fprintf(w, "  recent failures: %d\n", len(r.RecentFailures))
		for _, f := range r.RecentFailures {
			fmt.Fprintf(w, "    - %s pipeline=%s finished=%s reason=%s\n",
				f.JobID, f.Pipeline, f.Finished, f.Reason)
		}
	}
	if len(r.WaitingReasons) > 0 {
		explainPrintln(w, "  waiting reasons:")
		for _, reason := range r.WaitingReasons {
			fmt.Fprintf(w, "    - %s\n", reason)
		}
	}
	if r.ScanTruncated {
		explainPrintln(w, "  note: job scan was bounded; results may be truncated")
	}
}
