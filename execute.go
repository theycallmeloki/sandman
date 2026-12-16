package main

// Job execution: runJob and the execution-backend seam — the
// containerRunner/processRunner that run one pipeline transform, and the
// datum execution glue. The rest of the control plane lives in
// pipeline.go (spec validation + CRUD) and jobs.go (lifecycle).

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/jobs"
	"sandman/internal/store"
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
func (a jobRecordAdapter) SetOutputCommit(id string)   { a.rec.OutputCommit = id }
func (a jobRecordAdapter) StatsCommit() string         { return a.rec.StatsCommit }
func (a jobRecordAdapter) SetStatsCommit(id string)    { a.rec.StatsCommit = id }
func (a jobRecordAdapter) Manual() bool                { return a.rec.Manual }
func (a jobRecordAdapter) InputCommits() []string      { return a.rec.InputCommits }

// jobRecorder records terminal job transitions through persistJob (the
// worker/lifecycle authoritative-write wrapper).
func (d *daemon) jobRecorder(rec *jobRec) *jobs.Recorder {
	return &jobs.Recorder{
		Rec:     jobRecordAdapter{rec: rec},
		Now:     now,
		Persist: func(stage string) error { return d.persistJob(rec, stage) },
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
		return nil
	}
	return p.d.publishCommit(cp)
}

func (d *daemon) jobOutputCompleter() *jobs.Completer {
	return &jobs.Completer{Store: d.store, Publisher: jobPublisher{d: d}, Logf: log.Printf}
}

func (d *daemon) jobSettlement(rec *jobRec, pl pipelineRec, outDir string) *jobs.Settlement {
	hooks := jobs.SettlementHooks{
		Provenance: func(inputs []string) []string { return d.provenanceFor(inputs) },
		Logf:       log.Printf,
	}
	return jobs.NewSettlement(jobRecordAdapter{rec: rec}, d.jobRecorder(rec),
		d.jobOutputCompleter(), pl.Pipeline.Name, outputBranch(pl), outDir, hooks)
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
	dir := d.jobDir(id)
	outDir := filepath.Join(dir, "out")
	// the defers must register before any failure path: spawnJob already
	// put the job in the running map, and an early return without them
	// leaks the running handle (a later cancel waits 30s and errors) and
	// the standby activation count (the pipeline never returns to standby)
	defer d.unregisterRunning(id, rj)
	// a standby pipeline returns to standby once its work settles; the
	// defer covers every terminal path (success, failure, killed)
	defer d.standbySettle(pl.Pipeline.Name)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		log.Printf("job %s (%s): create output directory: %v", id, pl.Pipeline.Name, err)
		return
	}

	rec := pre
	if rec == nil {
		rec = newJobRec(pl, heads, id)
	}
	settlement := d.jobSettlement(rec, pl, outDir)
	recorder := settlement.Recorder
	fail := func(reason string) bool {
		// internal/jobs records the terminal failure durably; persistJob
		// logged the failure and recorded it on the pipeline when possible,
		// so a false result reports that the terminal record is not durable.
		return recorder.Fail(reason, "terminal failure") == nil
	}
	if err := d.persistJob(rec, "queued"); err != nil {
		// Without a durable request record the job cannot run or be
		// recovered; persistJob already made the failure observable.
		return
	}

	// Per-pipeline serialization: one job at a time, in spawn
	// order — the record is already saved, so a queued job is visible and
	// cancellable. A cancel that arrived while queued settles the job
	// killed without doing any work and passes the slot on.
	gate := d.jobGate(pl.Pipeline.Name)
	if !gate.enter(rj) {
		if _, err := os.Stat(filepath.Join(dir, "job.json")); err == nil {
			// the record may have been deleted while the job was queued
			// (deleteJob removes the whole job directory); never resurrect
			if err := recorder.Kill("cancelled while queued"); err != nil {
				return
			}
		}
		return
	}
	defer gate.release()

	// the slot is ours: the queued record becomes running
	rec.State = stateRunning
	if err := d.persistJob(rec, "running"); err != nil {
		fail("persist running state: " + err.Error())
		return
	}

	if propagated != "" {
		// an upstream stage failed, so this stage fails too — recorded,
		// never executed. The empty output commit keeps the DAG's
		// commits continuous, so the failure reaches every downstream stage
		// and the flush can walk the chain. Its output is still a revision
		// (notified unless cancelled/manual); internal/jobs owns the state
		// recording and empty-output publication ordering.
		settlement.PropagatedFailure(propagated, rj.cancelled.Load())
		return
	}

	// Execution evidence: the gate has handed this job its slot and the
	// job will now do work, so this — not Started, which is queue entry —
	// is the real execution start. Stamped after the propagated-failure
	// short-circuit because that job never executed: its record keeps
	// ExecutionStarted empty (explicit unknown) rather than fabricating a
	// zero-length execution. The image reference is the version snapshot
	// the record was created with; the digest is resolved once the
	// execution backend has actually run the image.
	rec.ExecutionStarted = now()
	if err := d.persistJob(rec, "execution start"); err != nil {
		fail("persist execution start: " + err.Error())
		return
	}

	// Placement: a pipeline may require its work to run on a host bearing
	// a placement label, and/or may request GPUs. Until a host that can
	// satisfy the request has registered, the job waits — its record was
	// saved at trigger time, so the pending work is durable — and the
	// pipeline surfaces the outage as the crashed state instead of
	// hanging silently. When a host that can registers, the wait
	// re-places automatically and the pipeline recovers: the same job,
	// the same input revision, exactly one output commit. A GPU request
	// is satisfied by concrete device indices reserved from the picked
	// host (never "all GPUs") and released when the job settles; a
	// cancel while unplaced settles the job killed like any other
	// in-flight cancel.
	gpuPerDatum := 0
	if tr := pl.Pipeline.Transform; tr != nil && tr.ResourceRequests != nil {
		gpuPerDatum = tr.ResourceRequests.GPU
	}
	wantGPU := 0
	if gpuPerDatum > 0 {
		// the whole job runs on one host; its datum pool is bounded by
		// the parallelism spec, so the reservation is the pool's ceiling
		// — a pipeline with parallelism 2 and 1 GPU per datum holds 2
		// devices for the job's lifetime
		workers := 1
		if pl.Pipeline.Parallelism != nil && pl.Pipeline.Parallelism.Constant > 0 {
			workers = pl.Pipeline.Parallelism.Constant
		}
		wantGPU = workers * gpuPerDatum
	}
	// Record the execution participant for the reproducibility manifest:
	// the control-plane daemon by default, overridden by the placed host
	// once placement resolves. Names/labels only, never addresses/paths.
	rec.Worker = d.name
	rec.WorkerKind = "daemon"
	var placedHost *execHost
	var placedGpus []int
	if pl.Pipeline.Placement != "" || wantGPU > 0 {
		for {
			if h, gpus, ok := d.hosts.pickAndReserve(pl.Pipeline.Placement, wantGPU); ok {
				placedHost = &h
				placedGpus = gpus
				break
			}
			var reason string
			switch {
			case wantGPU > 0 && pl.Pipeline.Placement != "":
				reason = fmt.Sprintf("no execution host bearing placement label %q with %d free GPUs", pl.Pipeline.Placement, wantGPU)
			case wantGPU > 0:
				reason = fmt.Sprintf("no execution host with %d free GPUs", wantGPU)
			default:
				reason = fmt.Sprintf("no execution host bearing placement label %q", pl.Pipeline.Placement)
			}
			d.markPipelineCrashed(pl.Pipeline.Name, reason)
			select {
			case <-rj.cancelCh:
				if err := recorder.Kill("cancelled while unplaced"); err != nil {
					return
				}
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
		// the job's devices are its own for its lifetime: release them
		// on every exit from runJob (success, failure, kill, propagated)
		defer d.hosts.release(placedHost.Name, placedGpus)
		rec.Worker = placedHost.Name
		rec.WorkerKind = "worker"
		rec.WorkerLabels = append([]string(nil), placedHost.Labels...)
		d.markPipelineRunning(pl.Pipeline.Name)
	}

	// Resolve the job's frozen input bindings and enumerate their datums;
	// the job's datum set depends on the input kind: a cross takes the
	// cartesian product, a join pairs files by their join key, a group
	// collects files by their group key. A side whose binding is
	// explicitly empty contributes no datums, so the product is empty.
	//
	// The bindings are the sole authority for what this job consumes:
	// queued-time head expansion is gone, and no current branch head is
	// ever read here. A missing/unresolvable binding fails the job
	// explicitly; a missing binding entry is an unsatisfied execution
	// request. Nested cross/join/group/union leaves are all bound at job
	// creation, with their view keys preserved.
	// internal/execution materializes the frozen per-leaf bindings into
	// immutable views and per-side heads; the datum engine below enumerates
	// those resolved views into datum sets.
	in := pl.Pipeline.Input
	mat, err := execution.Materialize(in, jobExecutionRequest(rec), d.store, d.store)
	if err != nil {
		fail(err.Error())
		return
	}
	sides := mat.Sides
	views := mat.Views
	topHeads := mat.TopHeads
	sideLists := make([][]datumSide, len(sides))
	for i, s := range sides {
		if len(s.Union) > 0 {
			// a union member of a cross contributes its own merged datums
			// even though it has no single head commit
			var us []datumSide
			for _, dt := range d.unionDatums(views, &s) {
				us = append(us, dt.Sides[0])
			}
			sideLists[i] = us
			continue
		}
		head := topHeads[i]
		if head.ID == "" {
			continue
		}
		view := views[s.Name]
		sd := enumerateDatums(view, s.Glob)
		sd = chunkSideDatums(sd, pl.Pipeline.ChunkSpec, view)
		for j := range sd {
			sd[j].Name = s.Name
		}
		sideLists[i] = sd
	}
	var datums []datum
	switch {
	case len(in.Union) > 0:
		datums = d.unionDatums(views, in)
	case len(in.Join) > 0:
		datums = joinDatums(views, sides)
	case len(in.Group) > 0:
		datums = groupDatums(views, sides)
	default:
		datums = crossDatums(sideLists)
	}
	for i := range datums {
		if len(datums[i].Sides) == 1 && datums[i].Sides[0].Merge != nil {
			continue // a union datum already carries its merged content hash
		}
		datums[i].Hash = datumHash(d.store, views, datums[i])
	}
	for _, dt := range datums {
		rec.DatumIDs = append(rec.DatumIDs, dt.ID)
	}
	if err := d.persistJob(rec, "datum ids"); err != nil {
		fail("persist datum ids: " + err.Error())
		return
	}
	// the datum set for log filters is the materialized top sides' full
	// input files; cross jobs filter by their sides' files.
	rec.Datums = mat.LogDatums
	if err := d.persistJob(rec, "datum set"); err != nil {
		fail("persist datum set: " + err.Error())
		return
	}

	// a job whose inputs contribute no datums settles successful with
	// nothing to produce — no output commit, so an empty wave never
	// propagates through the DAG (exactly one commit per wave; lone cross
	// jobs produce nothing downstream)
	if len(datums) == 0 {
		if err := settlement.ZeroDatumSuccess(); err != nil {
			return
		}
		return
	}

	// The job's container output is captured into the log store as it is
	// produced. A capture failure degrades to no logs, never to a broken
	// job: execution is the control plane's job, logs are the meta plane's.
	outCommit, err := d.store.StartCommit(pl.Pipeline.Name, outputBranch(pl), "")
	if err != nil {
		fail("start output commit: " + err.Error())
		if errors.Is(err, errNotFound) || errors.Is(err, store.ErrNotFound) {
			// the output repository vanished: the pipeline fails with
			// a recorded reason and stops scheduling
			d.markPipelineFailed(pl.Pipeline.Name, "output repository missing")
		}
		return
	}
	rec.OutputCommit = outCommit.ID
	if err := d.persistJob(rec, "output commit"); err != nil {
		fail("persist output commit: " + err.Error())
		return
	}

	// Dedup: a datum whose content is unchanged from a previous successful
	// run is skipped — the pipeline does not pay for data it already
	// processed — unless the pipeline reprocesses every job. The skip is
	// recorded on the job, never on the shared record: the record must
	// keep its last successful outcome so later jobs can still skip on it.
	// Every datum gets a placeholder record so the job's full datum set is
	// listable mid-flight with its input files.
	dedup := d.loadDedup(pl.Pipeline.Name)
	reprocess := pl.Pipeline.Reprocess
	rec.DatumStates = map[string]string{}
	skipped := map[string]bool{}
	// Failed-only replay: only the explicitly selected failed datums from
	// the original execution are executed. Every other datum keeps its
	// carried output from the pipeline dedup table and is recorded as
	// skipped, so successful items are never re-executed. Full replay
	// leaves the filter empty and processes every datum.
	var replayOnly map[string]bool
	if rec.ReplayMode == client.ReplayModeFailedOnly && len(rec.ReplayOnlyDatums) > 0 {
		replayOnly = make(map[string]bool, len(rec.ReplayOnlyDatums))
		for _, id := range rec.ReplayOnlyDatums {
			replayOnly[id] = true
		}
	}
	var todo []datum
	for _, dt := range datums {
		if replayOnly != nil && !replayOnly[dt.ID] {
			rec.DatumStates[dt.ID] = stateSkipped
			skipped[dt.ID] = true
			continue
		}
		if (replayOnly == nil || !replayOnly[dt.ID]) && dedupSkip(dedup, reprocess, dt) {
			rec.DatumStates[dt.ID] = stateSkipped
			skipped[dt.ID] = true
			continue
		}
		if _, ok := dedup[dt.ID]; !ok {
			var inputFiles []fileRef
			for _, sd := range dt.Sides {
				for _, f := range sd.Files {
					e := views[sd.Name][f]
					if h, err := e.Hash(d.store); err == nil {
						inputFiles = append(inputFiles, fileRef{Path: f, Hash: h, Size: e.Size()})
					}
				}
			}
			dedup[dt.ID] = datumState{Hash: dt.Hash, InputFiles: inputFiles}
		}
		todo = append(todo, dt)
	}

	// Terminal settlement hooks: statistics and egress run after the output
	// revision is durable but before downstream notification (inside
	// internal/jobs); the dedup table is rebuilt best-effort.
	settlement.EnableStats = pl.Pipeline.EnableStats
	settlement.HasEgress = pl.Pipeline.Egress != nil
	settlement.Hooks.WriteStats = func() string {
		return d.writeStatsCommit(pl, dedup, datums, d.provenanceFor(rec.InputCommits))
	}
	settlement.Hooks.Egress = func(fin client.Commit) error { return d.runEgress(pl, fin) }
	settlement.Hooks.SaveDedup = func(stage string) {
		d.saveDedupBestEffort(pl.Pipeline.Name, dedup, stage)
	}
	settlement.Hooks.InspectCommit = d.store.InspectCommit
	settlement.Hooks.NotifyCommit = d.notifyCommit
	settlement.Hooks.Logf = log.Printf

	jx := &jobExec{d: d, pl: pl, id: id, outDir: outDir, views: views,
		viewDirs: map[string]string{}, dedup: dedup, rj: rj, host: placedHost, gpus: placedGpus,
		transformHash: transformHash(pl.Pipeline.Transform)}
	jx.env = d.jobEnv(pl, id, outCommit.ID, sides, topHeads)
	// apply the pipeline's execution-environment customization: the
	// document's env vars join the job environment and
	// its volumes become mounts at /sandman/volumes/<name> — an
	// emptyDir volume is a fresh per-job directory
	if custom, err := parseCustomization(pl.Pipeline.Transform); err != nil {
		// validated at creation; reaching here is a provisioning failure;
		// the empty output is still a terminal revision (provenance and
		// downstream notification), not a silently dropped commit
		settlement.FailAndPublishEmpty(outCommit, "customization: "+err.Error(), "terminal failure", "")
		return
	} else if custom != nil {
		for k, v := range custom.Env {
			if !reservedEnv[k] {
				jx.extraEnv = append(jx.extraEnv, k+"="+v)
			}
		}
		for name, vol := range custom.Volumes {
			host := vol.HostPath
			if vol.EmptyDir {
				host = filepath.Join(d.jobDir(id), "volumes", name)
				os.MkdirAll(host, 0o755)
			}
			jx.extraMounts = append(jx.extraMounts, "-v", host+":/sandman/volumes/"+name)
		}
	}
	// secret bindings: each reference's key is
	// written as a file at MountPath/<key> and/or injected as the env
	// var, so secret values reach the execution environment before the
	// job starts. References sharing a MountPath merge into one bind
	// mount: the {name, mountPath} pattern declares
	// several keys at one path, and docker rejects duplicate mount
	// points for the same container path (exit 125). A key mounted
	// twice on one path (from two secrets, or twice from one) is an
	// ambiguity — rejected rather than silently overwritten.
	mountDirs := map[string]string{}            // mountPath -> host dir
	mountKeys := map[string]map[string]string{} // host dir -> key -> secret name
	for _, m := range pl.Pipeline.Transform.Secrets {
		if !store.ValidName(m.Name) {
			settlement.FailAndPublishEmpty(outCommit, "invalid secret name: "+m.Name, "terminal failure", "")
			return
		}
		srec, err := d.loadSecret(m.Name)
		if err != nil {
			settlement.FailAndPublishEmpty(outCommit, "secret: "+err.Error(), "terminal failure", "")
			return
		}
		if m.EnvVar != "" {
			v, ok := srec.Data[m.Key]
			if !ok {
				settlement.FailAndPublishEmpty(outCommit, fmt.Sprintf("secret %q has no key %q", m.Name, m.Key), "terminal failure", "")
				return
			}
			jx.extraEnv = append(jx.extraEnv, m.EnvVar+"="+v)
		}
		if m.MountPath != "" {
			dir, ok := mountDirs[m.MountPath]
			if !ok {
				dir = filepath.Join(d.jobDir(id), "secrets", strconv.Itoa(len(mountDirs)))
				// 0700 dir / 0600 files (secretfs.go): the bind carries
				// plaintext secret values from the store.
				if err := ensureSecretDir(dir); err != nil {
					settlement.FailAndPublishEmpty(outCommit, "secret mount: "+err.Error(), "terminal failure", "")
					return
				}
				mountDirs[m.MountPath] = dir
				mountKeys[dir] = map[string]string{}
				jx.extraMounts = append(jx.extraMounts, "-v", dir+":"+m.MountPath)
			}
			mount := func(key, val string) bool {
				if owner, dup := mountKeys[dir][key]; dup {
					settlement.FailAndPublishEmpty(outCommit,
						fmt.Sprintf("secret mount: key %q at %q already mounted from secret %q", key, m.MountPath, owner),
						"terminal failure", "")
					return false
				}
				mountKeys[dir][key] = m.Name
				if err := writeSecretFile(dir, key, val); err != nil {
					settlement.FailAndPublishEmpty(outCommit, "secret mount: "+err.Error(), "terminal failure", "")
					return false
				}
				return true
			}
			if m.Key != "" {
				v, ok := srec.Data[m.Key]
				if !ok {
					settlement.FailAndPublishEmpty(outCommit, fmt.Sprintf("secret %q has no key %q", m.Name, m.Key), "terminal failure", "")
					return
				}
				if !mount(m.Key, v) {
					return
				}
			} else {
				for k, v := range srec.Data {
					if !mount(k, v) {
						return
					}
				}
			}
		}
	}
	// the live execution context is visible to the datum API (a restart
	// aborts a datum's processing and re-runs it from scratch) while the
	// job runs; it leaves the registry with the running handle when the
	// job settles
	d.setJobExec(id, jx)

	// Whole-job deadline: at the boundary the job is cancelled and
	// its active containers killed; it settles as killed, never as a plain
	// failure. A job that already settled is unaffected (its containers are
	// unregistered by then). The timer is stopped when the job settles
	// (runJob returns after unregisterRunning): the late-fire guard would
	// no-op on done, but a pending timer would otherwise hold the closure
	// (and its rj references) live until the deadline.
	if tr := pl.Pipeline.Transform; tr.JobTimeout != "" {
		if dur, err := time.ParseDuration(tr.JobTimeout); err == nil {
			jobTimer := time.AfterFunc(dur, func() {
				select {
				case <-rj.done:
					return
				default:
				}
				rj.cancelled.Store(true)
				for _, n := range rj.containerNames() {
					exec.Command("docker", "kill", n).Run()
				}
			})
			defer jobTimer.Stop()
		}
	}
	failedAny := d.runDatums(jx, todo)
	// The datums have run (or were skipped), so the image is local and its
	// immutable digest is observable. A remote worker reported the digest
	// it executed directly; a local container run is resolved once here.
	// Every terminal path below saves the record, carrying the evidence.
	d.applyImageDigest(rec, jx)

	for _, dt := range datums {
		if _, ok := rec.DatumStates[dt.ID]; !ok {
			rec.DatumStates[dt.ID] = dedup[dt.ID].Outcome
		}
		switch rec.DatumStates[dt.ID] {
		case stateSuccess:
			rec.Processed++
		case stateRecovered:
			rec.Recovered++
		case stateFailed:
			rec.Failed++
		case stateSkipped:
			rec.Skipped++
		}
	}

	if failedAny {
		// Partial-output preservation: a failed job still uploads the
		// successful datums' outputs — the wave's completed work is a
		// real revision, not discarded with the failure. The job stays
		// failed (downstream propagates the failure), but the successful
		// outputs remain readable and re-runnable. mergeOutputs includes
		// successful/recovered/skipped datums' files and omits failed
		// datums' contributions. A killed job's output stays
		// all-or-nothing empty: stopping a pipeline is not a processing
		// event. A job with no successful output falls back to the empty
		// finish (parent view preserved, no tombstones). internal/jobs
		// owns the terminal state, publication, statistics, and dedup
		// ordering.
		killed := rj.cancelled.Load()
		reason := ""
		if !killed {
			reason = failedDatumReason(dedup, datums)
		}
		settlement.ExecutionFailure(outCommit, killed, reason, func() bool {
			if err := d.mergeOutputs(jx, datums, skipped); err != nil {
				return false
			}
			entries, err := os.ReadDir(outDir)
			return err == nil && len(entries) > 0
		})
		return
	}

	// Merge every datum's contribution into the output directory — a
	// processed datum's fresh files, a skipped datum's carried files.
	if err := d.mergeOutputs(jx, datums, skipped); err != nil {
		settlement.MergeFailure(outCommit, "merge output: "+err.Error())
		return
	}

	// Upload OUT into the output commit in one batch, then finish it (which
	// may trigger downstream pipelines). The output repository may have
	// been force-deleted while the job ran: that fails the job and
	// the pipeline rather than silently resurrecting the repo.
	if _, err := os.Stat(d.store.RepoDir(pl.Pipeline.Name)); err != nil {
		settlement.FailAndPublishEmpty(outCommit, "output repository missing: "+err.Error(), "terminal failure", "")
		d.markPipelineFailed(pl.Pipeline.Name, "output repository deleted while running")
		return
	}
	// The success path's post-publication work (statistics, egress, the
	// terminal success record, dedup) runs inside internal/jobs after the
	// commit is published but before downstream is notified, so a
	// post-publication failure still publishes its provenance and reaches
	// every downstream stage as a failure.
	settlement.SuccessOutput(outCommit, rj.cancelled.Load())

	// The output commit is a real revision of the output repo: its
	// downstream trigger already ran inside the publication helper (unless
	// this was a manual run, whose output is not a processing wave). The
	// statistics commit is the second wave.
	settlement.NotifyStats()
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
		Provenance: d.provenanceFor(rec.InputCommits),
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
func (d *daemon) runSpec(tr *client.Transform, nodeName, cname string, env []string, mounts []string, outDir string, capture io.Writer, argv, stdin []string) (int, string) {
	res := d.runner.Run(datumSpec(tr, nodeName, cname, env, mounts, outDir, capture, argv, stdin, nil))
	return res.Code, res.Tail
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
func runDatumContainer(tr *client.Transform, nodeName, cname string, env []string, mounts []string, outDir string, capture io.Writer, argv, stdin []string, gpus []int) (int, string, string) {
	spec := datumSpec(tr, nodeName, cname, env, mounts, outDir, capture, argv, stdin, gpus)
	spec.ResolveImageDigest = true // the worker's reply is the only evidence channel
	res := containerRunner{}.Run(spec)
	return res.Code, res.Tail, res.ImageDigest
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
