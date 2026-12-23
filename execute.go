package main

// Job execution: runJob and the execution-backend seam — the
// containerRunner/processRunner that run one pipeline transform, and the
// datum execution glue. The rest of the control plane lives in
// pipeline.go (spec validation + CRUD) and the job_*.go lifecycle files.

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"sandman/client"
	"sandman/internal/jobs"
)

// jobRecordAdapter exposes a persisted job record to internal/jobs
// terminal settlement without moving the daemon's record type or globals
// into the package.
type jobRecordAdapter struct{ rec *jobRec }

func (a jobRecordAdapter) JobID() string               { return a.rec.ID }
func (a jobRecordAdapter) JobPipeline() string         { return a.rec.Pipeline }
func (a jobRecordAdapter) State() string               { return a.rec.State }
func (a jobRecordAdapter) SetState(state string)       { a.rec.State = state }
func (a jobRecordAdapter) Reason() string              { return a.rec.Reason }
func (a jobRecordAdapter) SetReason(reason string)     { a.rec.Reason = reason }
func (a jobRecordAdapter) Finished() string            { return a.rec.Finished }
func (a jobRecordAdapter) SetFinished(finished string) { a.rec.Finished = finished }
func (a jobRecordAdapter) OutputCommit() string        { return a.rec.OutputCommit }
func (a jobRecordAdapter) SetOutputCommit(id string) {
	a.rec.OutputCommit = id
	// The propagated-failure path records terminal failure first and links
	// its empty output revision second; the immutable assessment is fixed
	// once that output commit identity is present.
	a.rec.assessmentDeferred = false
}

func (a jobRecordAdapter) DeferAssessment() {
	if !terminalJobState(a.rec.State) {
		a.rec.assessmentDeferred = true
	}
}
func (a jobRecordAdapter) StatsCommit() string      { return a.rec.StatsCommit }
func (a jobRecordAdapter) SetStatsCommit(id string) { a.rec.StatsCommit = id }
func (a jobRecordAdapter) Manual() bool             { return a.rec.Manual }
func (a jobRecordAdapter) InputCommits() []string   { return a.rec.InputCommits }
func (a jobRecordAdapter) KilledReason() string {
	if a.rec.TimedOut && a.rec.Timeout != nil {
		return a.rec.Timeout.Reason
	}
	return ""
}

// jobRecorder records terminal job transitions through persistJob (the
// worker/lifecycle authoritative-write wrapper).
func (d *daemon) jobRecorder(rec *jobRec) *jobs.Recorder {
	persist := func(stage string) error { return d.persistJob(rec, stage) }
	if jobIsHistoricalRec(rec) {
		// Historical records never mutate live pipeline state/health on a
		// persistence failure; the record write still propagates its error.
		persist = func(stage string) error {
			if err := d.saveJob(rec); err != nil {
				return fmt.Errorf("job %s (%s): persist %s: %w", rec.ID, rec.Pipeline, stage, err)
			}
			return nil
		}
	}
	return &jobs.Recorder{
		Rec:     jobRecordAdapter{rec: rec},
		Now:     now,
		Persist: persist,
	}
}

// saveJobRecorder records terminal job transitions whose caller can return
// a persistence error directly (using saveJob, not persistJob).
func (d *daemon) saveJobRecorder(rec *jobRec) *jobs.Recorder {
	return &jobs.Recorder{
		Rec:     jobRecordAdapter{rec: rec},
		Now:     now,
		Persist: func(stage string) error { return d.saveJob(rec) },
	}
}

// jobPublisher adapts the daemon's shared commitPublication primitive to
// internal/jobs. The package owns terminal output policy and ordering; the
// primitive owns the durable journal/head/notify order.
type jobPublisher struct{ d *daemon }

func (p jobPublisher) Publish(pub *jobs.Publication) (client.Commit, error) {
	cp := &commitPublication{
		Repo:         pub.Repo,
		Branch:       pub.Branch,
		Provenance:   pub.Provenance,
		Open:         pub.Open,
		Empty:        pub.Empty,
		Linear:       pub.Linear,
		LockRepo:     pub.LockRepo,
		Notify:       pub.Notify,
		AfterPublish: pub.AfterPublish,
	}
	// The terminal upload/tombstone hook may flip the publication to empty
	// (all-or-nothing); mirror that decision onto the shared primitive's
	// publication before it finishes the commit.
	cp.Prepare = func(commitID string) error {
		if pub.Prepare != nil {
			if err := pub.Prepare(commitID); err != nil {
				return err
			}
		}
		cp.Empty = pub.Empty
		if pub.BeforeFinish != nil {
			return pub.BeforeFinish(commitID, cp.Empty)
		}
		return nil
	}
	return p.d.publishCommit(cp)
}

func (d *daemon) jobOutputCompleter() *jobs.Completer {
	return &jobs.Completer{Store: d.store, Publisher: jobPublisher{d: d}, Logf: log.Printf}
}

func (d *daemon) jobSettlement(rec *jobRec, pl pipelineRec, outDir string) *jobs.Settlement {
	hooks := jobs.SettlementHooks{
		Provenance: func(inputs []string) []string { return d.jobCompletion().ProvenanceFor(inputs) },
		Logf:       log.Printf,
	}
	settlement := jobs.NewSettlement(jobRecordAdapter{rec: rec}, d.jobRecorder(rec),
		d.jobOutputCompleter(), pl.Pipeline.Name, outputBranch(pl), outDir, hooks)
	policy := effectiveSideEffectPolicyForJob(rec)
	settlement.Policy = &policy
	return settlement
}

// outputBranch returns the branch a pipeline's output commits land on
// (default "master"). A pipeline triggers only on commits on the branches
// it watches, and writes its output commits to its configured output
// branch. Because the output lands on a possibly non-watched branch, a
// downstream pipeline that watches the default branch does not run until
// that branch is promoted onto the output commit (via CreateBranch
// retargeting) — scheduling keys off branch pointers rather than commit
// existence.
func outputBranch(pl pipelineRec) string {
	if pl.Pipeline.OutputBranch == "" {
		return defaultBranch
	}
	return pl.Pipeline.OutputBranch
}

// runJob coordinates one job: enumerate the input sides' datums, take
// their cartesian product, run the datums with a bounded worker pool, merge
// their outputs into the single output commit, and record the per-datum
// outcomes in the pipeline's dedup table. Dispatch materializes the job's
// frozen per-input bindings (one commit per input leaf, empty where a side
// had no head at job creation); queued jobs never expand to later branch
// heads. A lone cross side whose partner was empty still gets a job; its
// cross contributes no datums.
// Datum dedup: a datum whose content hash is unchanged from a previous
// successful run is skipped rather than re-executed — the job still
// produces its output commit but does not re-run the transform for
// unchanged datums, so the job completes promptly. Skip detection compares
// the datum's final content against the last successful processing, not
// the sequence of intermediate changes, so a file deleted and re-added
// with byte-identical content is skipped, not reprocessed; the skip is
// recorded on the job, never on the shared record, so the record keeps its
// last successful outcome for later jobs to skip on. A pipeline configured
// to reprocess on every job instead re-executes all of its datums on each
// job, regenerating each datum's output from the data current at
// processing time rather than carrying forward prior output.
// Failure propagation: when a job's upstream stage failed, the propagated
// failure marks this stage failed without executing, and its empty output
// commit keeps the DAG continuous so the failure reaches every downstream
// stage and the flush can walk the chain; the terminal state is durably
// recorded before the output commit finishes. A failed output is still a
// revision, so each downstream stage is triggered and fails in turn, and
// flushing the failing commit returns every stage's job with its terminal
// failed state rather than erroring.
// One-commit contract: each finished input commit triggers exactly one job
// per pipeline, and a job that recursively copies whole input directories
// (even a full repository directory, spanning many files) completes to
// exactly one output commit serving the full cumulative branch state — the
// file added by an earlier commit stays readable with its exact content
// from a later job's output; no commit merges with another or is dropped.
// Whole-job deadline: a job whose cumulative execution exceeds its
// configured job timeout is killed at the boundary — its active containers
// are killed and it settles as killed, never a plain failure — with the
// recorded start-to-finish duration equal to the configured timeout; the
// job stays observable while running even though it is destined to be
// killed.
// Cross resolution: when a cross member is a union of two branches of one
// repository, the union's branches are bound and keyed by branch
// (unionBranchKey) so they stay distinct in the views, and the union
// member contributes its own merged datums even though it has no single
// head commit; the cross's other legs resolve to the current head of their
// branch at job-creation time, not to a provenance-derived commit, and
// exactly one job is created for the flush.
// Output-repo survival: when a running pipeline's output repository is
// force-deleted, the job must not silently resurrect the repo — the
// output-repo existence check fails the job and marks the pipeline failed
// with a reason, and the scheduler survives (no crash loop) so a later
// healthy pipeline on the same input runs to completion; recovery requires
// operator action: recreate the repository, then update the pipeline.
// Placement: a pipeline may require its work to run on a host bearing a
// placement label, never enumerating a host address or identity; a job
// completes only once a host bearing the required label is available.
// Until such a host has registered, the job waits — its record was saved
// at trigger time, so the pending job and its input revision are durable
// across the outage — and the pipeline surfaces the outage as the crashed
// state with a recorded reason instead of hanging. When a host bearing
// the label later registers, the pending work re-places automatically and
// the same job completes producing exactly one output commit with correct
// content, and the pipeline returns from crashed to running without
// recreation or manual re-trigger.
func (d *daemon) runJob(pl pipelineRec, heads []client.Commit, id, propagated string, pre *jobRec, rj *runningJob) {
	d.newJobOrchestrator().Run(pl, heads, id, propagated, pre, rj)
}

// dedupSkip reports whether a datum may be carried forward from the
// pipeline dedup table instead of re-executed.
func dedupSkip(dedup map[string]datumState, reprocess bool, dt datum) bool {
	st, ok := dedup[dt.ID]
	return ok && !reprocess && st.Outcome == stateSuccess && st.Hash == dt.Hash
}

// publishTerminalOutput is the single publication path for a job's
// terminal output. It runs through the shared publication primitive, which
// journals the downstream delivery before advancing the head and notifies
// only after the finished revision (with its provenance) is durable.
//
// Concurrent jobs of one pipeline open their output commits at job start
// and finish here; the per-output-repo publication lock plus the re-parent
// keeps the branch linear — the later finish lands on the earlier finished
// commit, never orphaning it — so pipeline output is never lost to the
// store's expected-head conflict check. A writer outside the pipeline (the
// commit API, a git push) may still move the head between the re-parent and
// the finish; that is a real conflict, and the bounded re-parent retry
// resolves it against the new head instead of failing the job.
//
// A failed upload closes the commit empty (all-or-nothing) and still
// publishes its provenance; settle is the success path's post-publication
// work (statistics, egress, and the terminal success record). It may turn
// the job into a failure and runs before downstream notification, so the
// trigger observes that failure and propagates it. A killed job's output
// and a manual run's are not processing waves: they publish (the DAG stays
// continuous) but store a suppressed delivery instead of notifying. Callers
// that pass no settle must save the terminal job record before calling —
// the trigger resolves the producing job to propagate a failure.
func (d *daemon) publishTerminalOutput(pl pipelineRec, rec *jobRec, outCommit client.Commit, outDir string, empty, killed bool, settle func(client.Commit, error)) (client.Commit, error) {
	return d.jobOutputCompleter().Publish(jobs.Output{
		Repo:       pl.Pipeline.Name,
		Branch:     outputBranch(pl),
		Provenance: d.jobCompletion().ProvenanceFor(rec.InputCommits),
		Open:       outCommit,
		Dir:        outDir,
		Empty:      empty,
		Killed:     killed,
		Manual:     rec.Manual,
		After:      settle,
	})
}

// copyDir copies every file under src into dst, preserving relative paths.
// It is the default entry point: a pipeline declared with no command and
// no stdin runs this, so a single-input pipeline's output commit contains
// one file per input file, same relative name and identical content (the
// core copy pipeline contract; a bare default command must never drop or
// alter a matched input file). Returns 0 on success, 1 on any failure.
func copyDir(src, dst string) int {
	ok := true
	filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			ok = false
			return nil
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			ok = false
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			ok = false
			return nil
		}
		target := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			ok = false
			return nil
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			ok = false
		}
		return nil
	})
	if !ok {
		return 1
	}
	return 0
}

// datumSpec describes one command run through the execution-backend seam:
// the transform's image, argv, env, mounts, resources, identity,
// and stdin, plus the PathMap translating the execution-internal paths
// (/sandman/out, /sandman/in/<side>, /sandman/view/<side>, /tmp) to the
// staging directories the process backend runs against directly.
func datumSpec(tr *client.Transform, nodeName, cname string, env []string, mounts []string, outDir string, capture io.Writer, argv, stdin []string, gpus []int) JobSpec {
	pathMap := map[string]string{"/sandman/out": outDir}
	for i := 0; i+1 < len(mounts); i += 2 {
		if !strings.HasPrefix(mounts[i], "-v") {
			continue
		}
		host, rest, ok := strings.Cut(mounts[i+1], ":")
		if !ok {
			continue
		}
		container, _, _ := strings.Cut(rest, ":") // drop a ":ro"/":rw" mode
		pathMap[container] = host
	}
	return JobSpec{
		Image:            tr.Image,
		NodeName:         nodeName,
		Name:             cname,
		Cmd:              argv,
		Stdin:            stdin,
		Env:              env,
		Mounts:           mounts,
		OutDir:           outDir,
		Capture:          capture,
		Workdir:          tr.Workdir,
		User:             tr.User,
		ResourceLimits:   tr.ResourceLimits,
		ResourceRequests: tr.ResourceRequests,
		PathMap:          pathMap,
		Gpus:             gpus,
	}
}

// runSpec executes one command on the daemon's execution backend (the
// control plane's executor; the worker's executor is runDatumContainer).
// The daemon's own executor never allocates GPUs: GPU work is placed on
// registered execution hosts, so a service run requesting GPUs without
// an allocation fails provisioning explicitly rather than degrading.
func (d *daemon) runSpec(tr *client.Transform, nodeName, cname string, env []string, mounts []string, outDir string, capture io.Writer, argv, stdin []string) (int, string, *float64) {
	res := d.runner.Run(datumSpec(tr, nodeName, cname, env, mounts, outDir, capture, argv, stdin, nil))
	return res.Code, res.Tail, res.CPUSeconds
}

// applyImageDigest records the immutable digest the execution resolved for
// the job's image. A remote execution host reports the digest it actually
// ran; for local execution the container backend is asked once after the
// datums finish, when the image is necessarily local. A backend without an
// image concept, an image with no repo digest, or a non-container local
// runner leaves the record's digest nil — explicit unknown, never a
// fabricated value.
func (d *daemon) applyImageDigest(rec *jobRec, jx *jobExec) {
	if rec.ImageDigest != nil {
		return
	}
	digest := jx.imageDigestValue()
	if digest == "" && jx.host == nil && jx.imageExecuted() {
		if resolver, ok := d.runner.(ImageDigester); ok {
			if resolved, err := resolver.ImageDigest(jobExecutionImage(jx.pl.Pipeline.Transform)); err == nil {
				digest = resolved
			}
		}
	}
	if digest != "" {
		rec.ImageDigest = &digest
	}
}

// runDatumContainer runs one command through the container backend — the
// remote execution host's worker executor: nodeName is the host
// identity the container is labelled with; gpus are the device indices
// the control plane allocated for this attempt (empty = no GPU). The
// resolved image digest travels back with the result so the control plane
// can record what the worker executed.
func runDatumContainer(tr *client.Transform, nodeName, cname string, env []string, mounts []string, outDir string, capture io.Writer, argv, stdin []string, gpus []int) (int, string, string, *float64) {
	spec := datumSpec(tr, nodeName, cname, env, mounts, outDir, capture, argv, stdin, gpus)
	spec.ResolveImageDigest = true // the worker's reply is the only evidence channel
	res := containerRunner{}.Run(spec)
	return res.Code, res.Tail, res.ImageDigest, res.CPUSeconds
}

// shQuote single-quotes s for /bin/sh (busybox included).
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// joinSh renders argv as a single shell command, each element quoted.
func joinSh(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = shQuote(a)
	}
	return strings.Join(parts, " ")
}
