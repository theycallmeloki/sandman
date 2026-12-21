package main

// Long-chain workflow invariant harness (sandman-jtla, M14 qualification).
//
// One deterministic in-process chain exercises the production seams end to
// end against the real daemon HTTP API and store:
//
//   ingest -> train -> validate -> promote -> backfill -> replay ->
//   backup -> restore -> rollback -> GC -> replay again
//
// Every stage asserts its own invariants and names the stage and the broken
// invariant on failure. The fixture is bounded, process-backend only, and
// needs no Docker, network, or external service.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/execution"
	"sandman/internal/promotion"
)

const wfImageDigest = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

type workflowHarness struct {
	t     *testing.T
	stage string
	d     *daemon
	c     *client.Client
	state string
}

type workflowChainResult struct {
	raw          client.Commit
	sample       string
	ingestJob    client.Job
	trainJob     client.Job
	validateJob  client.Job
	ingestOutput string
	trainOutput  string
	validateOut  string
}

func newWorkflowHarness(t *testing.T) *workflowHarness {
	t.Helper()
	state := t.TempDir()
	d := propDaemon(t, state, "workflow")
	d.runner = &reproRunner{processRunner: &processRunner{}, digest: wfImageDigest}
	propDrainCleanup(t, d)
	h := &workflowHarness{t: t, stage: "setup", d: d, state: state}
	h.setEndpoint(d, state)
	return h
}

func (h *workflowHarness) at(stage string) {
	h.t.Helper()
	h.stage = stage
}

func (h *workflowHarness) setEndpoint(d *daemon, state string) {
	h.t.Helper()
	srv := httptest.NewServer(d.apiHandler())
	h.t.Cleanup(srv.Close)
	h.d = d
	h.state = state
	h.c = client.New(strings.TrimPrefix(srv.URL, "http://"))
}

func (h *workflowHarness) failf(format string, args ...any) {
	h.t.Helper()
	all := append([]any{h.stage}, args...)
	h.t.Fatalf("workflow invariant stage %q: "+format, all...)
}

func (h *workflowHarness) require(cond bool, format string, args ...any) {
	h.t.Helper()
	if !cond {
		h.failf(format, args...)
	}
}

func (h *workflowHarness) noErr(err error, what string) {
	h.t.Helper()
	if err != nil {
		h.failf("%s: %v", what, err)
	}
}

func workflowTerminal(state string) bool { return terminalJobState(state) }

func workflowContains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func (h *workflowHarness) commit(repo, branch, path, content, description string) client.Commit {
	h.t.Helper()
	started, err := h.c.StartCommit(repo, branch, description)
	h.noErr(err, "start commit "+repo+"@"+branch)
	h.noErr(h.c.PutFile(started.ID, path, []byte(content)), "put "+path)
	finished, err := h.c.FinishCommit(started.ID, description, false)
	h.noErr(err, "finish commit "+started.ID)
	h.require(finished.Finished && finished.ID == started.ID, "finished commit = %+v, want finished %s", finished, started.ID)
	return finished
}

func (h *workflowHarness) waitJobID(id string) client.Job {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		rec, err := h.d.loadJobRec(id)
		if err == nil && workflowTerminal(rec.State) && rec.Finished != "" {
			job, ierr := h.c.InspectJob(id)
			h.noErr(ierr, "inspect terminal job "+id)
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
	rec, err := h.d.loadJobRec(id)
	h.failf("job %s did not become terminal (record=%+v err=%v)", id, rec, err)
	return client.Job{}
}

// waitJobSettled waits until the job has left the daemon's running registry,
// which happens after any post-terminal work such as output-commit
// abandonment or publication delivery completes.
func (h *workflowHarness) waitJobSettled(id string) {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		h.d.jobsMu.Lock()
		_, active := h.d.running[id]
		h.d.jobsMu.Unlock()
		if !active {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.failf("job %s did not finish post-terminal settlement", id)
}

// awaitFault waits for an injected-fault callback to observe its step. Tests
// must not clear a fault before this signal, because publication and job
// settlement run asynchronously relative to durable terminal job records.
func (h *workflowHarness) awaitFault(faulted <-chan struct{}, what string) {
	h.t.Helper()
	select {
	case <-faulted:
	case <-time.After(20 * time.Second):
		h.failf("%s boundary fault did not fire", what)
	}
}

func (h *workflowHarness) waitPipelineJob(pipeline, inputCommit string) client.Job {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last []client.Job
	for time.Now().Before(deadline) {
		last = h.d.mustListJobs()
		for _, j := range last {
			if j.Pipeline != pipeline || !workflowTerminal(j.State) || j.Finished == "" {
				continue
			}
			if !workflowContains(j.InputCommits, inputCommit) {
				continue
			}
			return h.waitJobID(j.ID)
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.failf("pipeline %s produced no terminal job for input %s (jobs=%+v)", pipeline, inputCommit, last)
	return client.Job{}
}

func (h *workflowHarness) waitQuiescent() {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		active := h.d.runtime().publicationDeliveries.Active()
		if !active {
			for _, rec := range h.d.allCommitDeliveries() {
				if rec.State == deliveryPending || rec.State == deliveryDelivering {
					active = true
					break
				}
			}
		}
		if !active {
			h.d.jobsMu.Lock()
			active = len(h.d.running) > 0
			h.d.jobsMu.Unlock()
		}
		if !active {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.failf("daemon did not quiesce (running=%d deliveries=%+v)", len(h.d.running), h.d.allCommitDeliveries())
}

func (h *workflowHarness) readFile(commitID, path string) string {
	h.t.Helper()
	b, err := h.c.GetFile(commitID, path)
	h.noErr(err, "get "+path+" from "+commitID)
	return string(b)
}

func (h *workflowHarness) branchHead(repo, branch string) string {
	h.t.Helper()
	br, err := h.c.InspectBranch(repo, branch)
	h.noErr(err, "inspect branch "+repo+"@"+branch)
	return br.Head
}

func (h *workflowHarness) expectQuality(job client.Job, wantedChecks ...string) {
	h.t.Helper()
	h.require(job.State == stateSuccess, "job %s state=%q reason=%q, want success", job.ID, job.State, job.Reason)
	h.require(job.Quality != nil, "job %s has no quality summary", job.ID)
	h.require(job.Quality.State == client.QualityStatePassed && job.Quality.Passed && !job.Quality.Quarantined && job.Quality.ReportAvailable,
		"job %s quality summary=%+v, want passed with report", job.ID, job.Quality)
	rep := job.QualityReport
	h.require(rep != nil, "job %s has no embedded quality report", job.ID)
	h.require(rep.SchemaVersion == 1 && rep.Passed && !rep.Quarantined && rep.JobID == job.ID &&
		rep.Pipeline == job.Pipeline && rep.OutputCommit == job.OutputCommit,
		"job %s quality report=%+v does not bind job/pipeline/output %s/%s", job.ID, rep, job.Pipeline, job.OutputCommit)
	contract := rep.QualityContract
	h.require(contract != nil && contract.Required && contract.Outcome == "passed" &&
		contract.PolicyHash != "" && contract.ReportHash != "" &&
		contract.JobID == job.ID && contract.OutputCommit == job.OutputCommit &&
		contract.Pipeline == job.Pipeline,
		"job %s quality contract=%+v, want bound passing contract", job.ID, contract)
	got := map[string]bool{}
	for _, c := range rep.Checks {
		got[c.Name] = c.Passed
	}
	for _, name := range wantedChecks {
		passed, ok := got[name]
		h.require(ok && passed, "job %s quality report missing passed check %q (checks=%+v)", job.ID, name, rep.Checks)
	}
}

func (h *workflowHarness) createPipelines() {
	h.t.Helper()
	pipelines := []client.Pipeline{
		{
			Name: "ingest",
			Transform: &client.Transform{
				Image: "alpine:3.21",
				Cmd: []string{"sh", "-c",
					`v=$(cat "$raw/sample.txt"); printf '%s\n' "$v" > "$OUT/sample.txt"; printf '{"ingested":"%s"}\n' "$v" > "$OUT/ingest.json"`},
			},
			Input:        &client.Input{Name: "raw", Repo: "raw", Branch: "master", Glob: "/"},
			OutputBranch: "candidate",
			Quality:      json.RawMessage(`{"minFiles":2,"requiredPaths":["sample.txt","ingest.json"]}`),
		},
		{
			Name: "train",
			Transform: &client.Transform{
				Image: "alpine:3.21",
				Cmd: []string{"sh", "-c",
					`v=$(cat "$ingest/sample.txt"); printf 'model=%s\n' "$v" > "$OUT/model.txt"; printf '{"schema":1,"model":"%s"}\n' "$v" > "$OUT/metrics.json"`},
			},
			Input:        &client.Input{Name: "ingest", Repo: "ingest", Branch: "candidate", Glob: "/"},
			OutputBranch: "candidate",
			Quality:      json.RawMessage(`{"minFiles":2,"requiredPaths":["model.txt","metrics.json"]}`),
		},
		{
			Name: "validate",
			Transform: &client.Transform{
				Image: "alpine:3.21",
				Cmd: []string{"sh", "-c",
					`v=$(cat "$train/model.txt"); cp "$train/model.txt" "$OUT/model.txt"; printf '{"model":"%s","status":"validated"}\n' "$v" > "$OUT/validation.json"`},
			},
			Input:        &client.Input{Name: "train", Repo: "train", Branch: "candidate", Glob: "/"},
			OutputBranch: "candidate",
			Quality:      json.RawMessage(`{"minFiles":2,"requiredPaths":["model.txt","validation.json"]}`),
		},
	}
	for _, p := range pipelines {
		h.noErr(h.c.CreatePipeline(p), "create pipeline "+p.Name)
	}
}

func (h *workflowHarness) runChain(sample, expectedModel string) workflowChainResult {
	h.t.Helper()
	res := workflowChainResult{sample: sample}
	h.at("ingest")
	res.raw = h.commit("raw", "master", "sample.txt", sample+"\n", "ingest "+sample)

	res.ingestJob = h.waitPipelineJob("ingest", res.raw.ID)
	h.expectQuality(res.ingestJob, "minFiles", "requiredPaths")
	h.require(res.ingestJob.OutputCommit != "", "ingest job %s has no output commit", res.ingestJob.ID)
	res.ingestOutput = res.ingestJob.OutputCommit
	h.require(h.readFile(res.ingestOutput, "sample.txt") == sample+"\n",
		"ingest output sample.txt=%q, want %q", h.readFile(res.ingestOutput, "sample.txt"), sample+"\n")
	h.require(h.readFile(res.ingestOutput, "ingest.json") == `{"ingested":"`+sample+`"}`+"\n",
		"ingest output ingest.json=%q", h.readFile(res.ingestOutput, "ingest.json"))
	h.require(h.branchHead("ingest", "candidate") == res.ingestOutput,
		"ingest candidate head=%s, want %s", h.branchHead("ingest", "candidate"), res.ingestOutput)

	h.at("train")
	res.trainJob = h.waitPipelineJob("train", res.ingestOutput)
	h.expectQuality(res.trainJob, "minFiles", "requiredPaths")
	h.require(res.trainJob.OutputCommit != "", "train job %s has no output commit", res.trainJob.ID)
	res.trainOutput = res.trainJob.OutputCommit
	h.require(h.readFile(res.trainOutput, "model.txt") == "model="+expectedModel+"\n",
		"train output model.txt=%q, want model=%s", h.readFile(res.trainOutput, "model.txt"), expectedModel)
	h.require(h.readFile(res.trainOutput, "metrics.json") == `{"schema":1,"model":"`+expectedModel+`"}`+"\n",
		"train output metrics.json=%q", h.readFile(res.trainOutput, "metrics.json"))
	h.require(h.branchHead("train", "candidate") == res.trainOutput,
		"train candidate head=%s, want %s", h.branchHead("train", "candidate"), res.trainOutput)

	h.at("validate")
	res.validateJob = h.waitPipelineJob("validate", res.trainOutput)
	h.expectQuality(res.validateJob, "minFiles", "requiredPaths")
	h.require(res.validateJob.OutputCommit != "", "validate job %s has no output commit", res.validateJob.ID)
	res.validateOut = res.validateJob.OutputCommit
	h.require(h.readFile(res.validateOut, "model.txt") == "model="+expectedModel+"\n",
		"validate output model.txt=%q", h.readFile(res.validateOut, "model.txt"))
	h.require(h.readFile(res.validateOut, "validation.json") == `{"model":"model=`+expectedModel+`","status":"validated"}`+"\n",
		"validate output validation.json=%q", h.readFile(res.validateOut, "validation.json"))
	h.require(h.branchHead("validate", "candidate") == res.validateOut,
		"validate candidate head=%s, want %s", h.branchHead("validate", "candidate"), res.validateOut)
	return res
}

func TestWorkflowInvariantLongChain(t *testing.T) {
	h := newWorkflowHarness(t)

	h.at("setup")
	h.noErr(h.c.CreateRepo("raw"), "create raw repo")
	h.createPipelines()

	first := h.runChain("v1", "v1")

	// Bootstrap production at the first validated revision. Promotion of the
	// next revision will roll back to this exact commit.
	h.noErr(h.c.CreateBranch("validate", "production", first.validateOut),
		"bootstrap validate@production at "+first.validateOut)
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"bootstrapped validate production head=%s, want %s", h.branchHead("validate", "production"), first.validateOut)

	second := h.runChain("v2", "v2")
	h.require(second.validateOut != first.validateOut, "v2 validate output left v1 output unchanged")
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"production advanced before promotion: head=%s, want %s", h.branchHead("validate", "production"), first.validateOut)
	h.waitQuiescent()

	h.at("promote")
	planReq := client.PromotionPlanRequest{
		Action:           promotion.ActionPromote,
		Source:           "validate@candidate",
		Destination:      "validate@production",
		ValidationPolicy: promotion.PolicyRequire,
	}
	plan, err := h.c.PromotePlan(planReq)
	h.noErr(err, "promotion plan")
	h.require(plan.DryRun && plan.Applyable && len(plan.Blocking) == 0,
		"promotion plan not applyable: %+v", plan)
	h.require(plan.Action == promotion.ActionPromote && plan.Source.Commit == second.validateOut &&
		plan.Destination.Ref == "validate@production" && plan.ExpectedDestinationHead == first.validateOut &&
		plan.ResultRevision == second.validateOut && plan.RollbackRevision != nil && *plan.RollbackRevision == first.validateOut &&
		plan.PlanHash != "",
		"promotion plan identity=%+v rollback=%v", plan, plan.RollbackRevision)
	h.require(plan.Validation.Policy == promotion.PolicyRequire && plan.Validation.Outcome == promotion.OutcomePassed,
		"promotion validation=%+v, want required pass", plan.Validation)
	h.require(len(plan.Validation.Checks) > 0, "promotion plan has no validation checks")
	for _, chk := range plan.Validation.Checks {
		h.require(chk.Required && chk.Status == promotion.OutcomePassed,
			"promotion validation check %s status=%s reason=%s, want required pass", chk.ID, chk.Status, chk.Reason)
	}
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"promotion plan mutated production head to %s", h.branchHead("validate", "production"))

	promoteKey := "workflow-promote-v2"
	promoted, err := h.c.ApplyPromotion(client.PromotionApplyRequest{
		Action:                  promotion.ActionPromote,
		Source:                  "validate@candidate",
		Destination:             "validate@production",
		ExpectedDestinationHead: first.validateOut,
		ExpectedSourceCommit:    second.validateOut,
		ExpectedPlanHash:        plan.PlanHash,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          promoteKey,
	})
	h.noErr(err, "promotion apply")
	h.require(promoted.Status == promotion.StatusCompleted && promoted.Action == promotion.ActionPromote &&
		promoted.Result.Applied && promoted.Result.BranchMoved &&
		promoted.Result.FromHead == first.validateOut && promoted.Result.ToHead == second.validateOut &&
		promoted.Destination.PriorHead == first.validateOut && promoted.Destination.ResultingHead == second.validateOut &&
		promoted.ResultRevision == second.validateOut &&
		promoted.RollbackRevision != nil && *promoted.RollbackRevision == first.validateOut &&
		promoted.Provenance.Complete && len(promoted.Provenance.ProducerJobs) == 1 &&
		promoted.Provenance.ProducerJobs[0].JobID == second.validateJob.ID &&
		promoted.Provenance.ProducerJobs[0].Eligible,
		"promotion record=%+v", promoted)
	h.require(h.branchHead("validate", "production") == second.validateOut,
		"production head=%s, want promoted %s", h.branchHead("validate", "production"), second.validateOut)
	h.require(h.readFile(second.validateOut, "validation.json") == `{"model":"model=v2","status":"validated"}`+"\n",
		"promoted revision validation.json changed")

	// Same-key retry is an idempotent replay: no second branch move/delivery.
	replayedApply, err := h.c.ApplyPromotion(client.PromotionApplyRequest{
		Action:                  promotion.ActionPromote,
		Source:                  "validate@candidate",
		Destination:             "validate@production",
		ExpectedDestinationHead: first.validateOut,
		ExpectedSourceCommit:    second.validateOut,
		ExpectedPlanHash:        plan.PlanHash,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          promoteKey,
	})
	h.noErr(err, "idempotent promotion apply")
	h.require(replayedApply.Replayed && replayedApply.ID == promoted.ID &&
		replayedApply.ResultRevision == promoted.ResultRevision &&
		replayedApply.Result.DeliveryKey == promoted.Result.DeliveryKey,
		"promotion replay=%+v, want replayed record %s", replayedApply, promoted.ID)
	h.require(h.branchHead("validate", "production") == second.validateOut,
		"promotion retry moved production head to %s", h.branchHead("validate", "production"))

	h.at("backfill")
	ingestCandidateHead := h.branchHead("ingest", "candidate")
	backfillRec, err := h.c.CreateBackfill(client.BackfillRequest{
		Repo:              "raw",
		Branches:          []string{"master"},
		From:              first.raw.ID,
		To:                second.raw.ID,
		MaxConcurrency:    1,
		DestinationBranch: "backfill",
		FailurePolicy:     client.BackfillFailureContinue,
	})
	h.noErr(err, "create backfill")
	h.require(backfillRec.SchemaVersion == client.BackfillSchemaVersion && backfillRec.ID != "" &&
		backfillRec.Progress.Total == 2 && len(backfillRec.Items) == 2,
		"accepted backfill=%+v", backfillRec)

	var finalBackfill client.BackfillRecord
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		rec, gerr := h.c.GetBackfill(backfillRec.ID)
		h.noErr(gerr, "get backfill "+backfillRec.ID)
		finalBackfill = rec
		if rec.State == client.BackfillStateSucceeded || rec.State == client.BackfillStateFailed || rec.State == client.BackfillStateCancelled {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.require(finalBackfill.State == client.BackfillStateSucceeded &&
		finalBackfill.Progress.Total == 2 && finalBackfill.Progress.Success == 2 &&
		finalBackfill.Progress.Failure == 0 && finalBackfill.Progress.Pending == 0 && finalBackfill.Progress.Running == 0,
		"backfill final=%+v", finalBackfill)
	h.require(len(finalBackfill.Items) == 2, "backfill items=%+v, want 2", finalBackfill.Items)
	wantRevisions := []string{first.raw.ID, second.raw.ID}
	var backfillHead string
	for i, item := range finalBackfill.Items {
		h.require(item.Pipeline == "ingest" && item.Revision == wantRevisions[i] && item.Branch == "master" &&
			item.DestinationBranch == "backfill" && item.State == client.BackfillItemSuccess &&
			item.JobID != "" && item.OutputCommit != "",
			"backfill item[%d]=%+v, want success for revision %s", i, item, wantRevisions[i])
		h.require(workflowContains(item.Provenance, wantRevisions[i]) && workflowContains(item.Provenance, item.OutputCommit),
			"backfill item[%d] provenance=%v, want revision %s and output %s", i, item.Provenance, wantRevisions[i], item.OutputCommit)
		out, lerr := h.d.store.LoadCommitByID(item.OutputCommit)
		h.noErr(lerr, "load backfill output commit "+item.OutputCommit)
		h.require(out.Repo == "ingest" && out.Branch == "backfill" && out.Finished &&
			workflowContains(out.Provenance, wantRevisions[i]),
			"backfill output commit %s = repo %s branch %s finished=%t provenance=%v",
			out.ID, out.Repo, out.Branch, out.Finished, out.Provenance)
		jobRec, rerr := h.d.loadJobRec(item.JobID)
		h.noErr(rerr, "load backfill job "+item.JobID)
		h.require(jobRec.ExecutionPlan != nil && jobRec.ExecutionPlan.Mode == execution.ModeBackfill &&
			jobRec.ExecutionPlan.BackfillID == finalBackfill.ID &&
			jobRec.ExecutionPlan.OutputBranch == "backfill",
			"backfill job %s plan=%+v, want backfill plan for %s", jobRec.ID, jobRec.ExecutionPlan, finalBackfill.ID)
		backfillHead = item.OutputCommit
	}
	h.require(h.branchHead("ingest", "backfill") == backfillHead,
		"ingest backfill head=%s, want %s", h.branchHead("ingest", "backfill"), backfillHead)
	h.require(h.readFile(backfillHead, "sample.txt") == "v2\n",
		"backfill destination head sample.txt=%q, want v2", h.readFile(backfillHead, "sample.txt"))
	h.require(h.branchHead("ingest", "candidate") == ingestCandidateHead,
		"backfill moved ingest candidate head from %s to %s", ingestCandidateHead, h.branchHead("ingest", "candidate"))
	h.require(h.branchHead("raw", "master") == second.raw.ID,
		"backfill moved raw master head to %s", h.branchHead("raw", "master"))

	h.at("replay")
	replayRes, err := h.c.ReplayJob(second.trainJob.ID, false)
	h.noErr(err, "replay train job")
	h.require(replayRes.ReplayOf == second.trainJob.ID && replayRes.Mode == client.ReplayModeFull &&
		replayRes.JobID != "" && replayRes.JobID != second.trainJob.ID &&
		replayRes.OutputBranch == replayBranchFor(second.trainJob.ID) &&
		!replayRes.Deduplicated && replayRes.PlanComparison != nil && replayRes.PlanComparison.Matches &&
		replayRes.ExecutionPlan != nil && replayRes.ExecutionPlan.Mode == string(execution.ModeReplay),
		"replay result=%+v", replayRes)
	replayed := h.waitJobID(replayRes.JobID)
	h.expectQuality(replayed, "minFiles", "requiredPaths")
	h.require(replayed.OutputCommit != "" && replayed.OutputCommit != second.trainOutput,
		"replay output commit=%q, want distinct from original %q", replayed.OutputCommit, second.trainOutput)
	h.require(h.readFile(replayed.OutputCommit, "model.txt") == "model=v2\n" &&
		h.readFile(replayed.OutputCommit, "metrics.json") == `{"schema":1,"model":"v2"}`+"\n",
		"replay train output changed: model=%q metrics=%q",
		h.readFile(replayed.OutputCommit, "model.txt"), h.readFile(replayed.OutputCommit, "metrics.json"))
	h.require(h.branchHead("train", replayRes.OutputBranch) == replayed.OutputCommit,
		"train replay branch head=%s, want %s", h.branchHead("train", replayRes.OutputBranch), replayed.OutputCommit)
	h.require(h.branchHead("train", "candidate") == second.trainOutput,
		"replay moved train candidate head to %s", h.branchHead("train", "candidate"))
	replayRec, err := h.d.loadJobRec(replayed.ID)
	h.noErr(err, "load replay job record")
	h.require(replayRec.ReplayOf == second.trainJob.ID && replayRec.ReplayBranch == replayRes.OutputBranch &&
		replayRec.ExecutionPlan != nil && replayRec.ExecutionPlan.Mode == execution.ModeReplay &&
		replayRec.ExecutionPlan.OutputBranch == replayRes.OutputBranch &&
		replayRec.ExecutionPlan.ImageDigest != nil && *replayRec.ExecutionPlan.ImageDigest == wfImageDigest &&
		replayRec.Manifest != nil && replayRec.Manifest.ReplayOf == second.trainJob.ID &&
		replayRec.Manifest.ReplayBranch == replayRes.OutputBranch &&
		replayRec.Manifest.Transform.Image == "alpine@"+wfImageDigest &&
		len(replayRec.Manifest.Attempts) == 2,
		"replay job record lineage/plan/manifest=%+v plan=%+v manifest=%+v", replayRec, replayRec.ExecutionPlan, replayRec.Manifest)
	reattempt, err := h.c.ReplayJob(second.trainJob.ID, false)
	h.noErr(err, "repeat replay train job")
	h.require(reattempt.Deduplicated && reattempt.JobID == replayed.ID,
		"repeat replay=%+v, want deduplicated %s", reattempt, replayed.ID)
	h.waitQuiescent()

	h.at("backup")
	var archive bytes.Buffer
	h.noErr(h.c.Backup(&archive), "backup")
	h.require(archive.Len() > 0, "backup archive is empty")
	verified, err := backup.Verify(bytes.NewReader(archive.Bytes()))
	h.noErr(err, "verify backup archive")
	h.require(verified != nil && verified.FileCount > 0 && verified.Semantic != nil && verified.Semantic.Checked &&
		verified.Manifest != nil && len(verified.Manifest.Entries) == verified.FileCount,
		"verified backup=%+v", verified)
	entries := map[string]bool{}
	for _, e := range verified.Manifest.Entries {
		entries[e.Path] = true
	}
	for _, want := range []string{
		"promotions/" + promoted.ID + ".json",
		"jobs/" + second.validateJob.ID + "/job.json",
		"jobs/" + replayed.ID + "/job.json",
		"repos/validate/refs/production",
		"repos/ingest/refs/backfill",
	} {
		h.require(entries[want], "backup manifest missing %q", want)
	}
	backfillCaptured := false
	for path := range entries {
		if strings.HasPrefix(path, "backfills/"+finalBackfill.ID) {
			backfillCaptured = true
			break
		}
	}
	h.require(backfillCaptured, "backup manifest missing backfill record %s", finalBackfill.ID)

	archivePath := filepath.Join(t.TempDir(), "workflow-backup.tar.gz")
	h.noErr(os.WriteFile(archivePath, archive.Bytes(), 0o600), "write backup archive")

	h.at("restore")
	restoreDir := filepath.Join(t.TempDir(), "restored-state")
	drill, err := backup.RunDrill(backup.DrillOptions{ArchivePath: archivePath, TargetDir: restoreDir, Deep: true})
	h.noErr(err, "restore drill")
	h.require(drill != nil && drill.Status == "success" && drill.FileCount > 0 &&
		drill.RestoredFiles == drill.FileCount && drill.StateInventoryOK && drill.SemanticChecked &&
		drill.RecordsChecked > 0 && len(drill.InvalidRecords) == 0,
		"restore drill result=%+v", drill)
	h.require(drill.DeepCheck != nil && drill.DeepCheck.Status == "passed" && drill.DeepCheck.Complete &&
		drill.DeepCheck.Summary.Violations == 0 && drill.DeepCheck.Summary.ChecksFailed == 0,
		"restore drill deep check=%+v", drill.DeepCheck)

	restored := propStartRestoredDaemon(t, restoreDir, "workflow-restored")
	restored.runner = &reproRunner{processRunner: &processRunner{}, digest: wfImageDigest}
	h.setEndpoint(restored, restoreDir)

	h.require(h.branchHead("validate", "production") == second.validateOut,
		"restored production head=%s, want %s", h.branchHead("validate", "production"), second.validateOut)
	h.require(h.branchHead("raw", "master") == second.raw.ID,
		"restored raw master head=%s, want %s", h.branchHead("raw", "master"), second.raw.ID)
	h.require(h.branchHead("ingest", "backfill") == backfillHead,
		"restored ingest backfill head=%s, want %s", h.branchHead("ingest", "backfill"), backfillHead)
	h.require(h.branchHead("train", replayRes.OutputBranch) == replayed.OutputCommit,
		"restored train replay head=%s, want %s", h.branchHead("train", replayRes.OutputBranch), replayed.OutputCommit)
	h.require(h.readFile(second.validateOut, "model.txt") == "model=v2\n" &&
		h.readFile(second.validateOut, "validation.json") == `{"model":"model=v2","status":"validated"}`+"\n",
		"restored production files changed")
	h.require(h.readFile(backfillHead, "sample.txt") == "v2\n", "restored backfill files changed")
	h.require(h.readFile(replayed.OutputCommit, "model.txt") == "model=v2\n", "restored replay files changed")
	restoredPromotion, err := h.c.InspectPromotion(promoted.ID)
	h.noErr(err, "inspect restored promotion")
	h.require(restoredPromotion.ID == promoted.ID && restoredPromotion.Status == promotion.StatusCompleted &&
		restoredPromotion.ResultRevision == second.validateOut && restoredPromotion.Result.DeliveryKey == promoted.Result.DeliveryKey,
		"restored promotion=%+v", restoredPromotion)
	restoredBackfill, err := h.c.GetBackfill(finalBackfill.ID)
	h.noErr(err, "inspect restored backfill")
	h.require(restoredBackfill.ID == finalBackfill.ID && restoredBackfill.State == client.BackfillStateSucceeded &&
		len(restoredBackfill.Items) == 2 && restoredBackfill.Items[1].OutputCommit == backfillHead,
		"restored backfill=%+v", restoredBackfill)
	restoredReplay, err := h.c.InspectJob(replayed.ID)
	h.noErr(err, "inspect restored replay job")
	h.require(restoredReplay.ID == replayed.ID && restoredReplay.State == stateSuccess &&
		restoredReplay.OutputCommit == replayed.OutputCommit && restoredReplay.Quality != nil && restoredReplay.Quality.Passed,
		"restored replay job=%+v", restoredReplay)
	for _, id := range []string{first.validateJob.ID, second.validateJob.ID, replayed.ID} {
		rep, qerr := h.c.InspectJobQuality(id)
		h.noErr(qerr, "inspect restored quality report "+id)
		h.require(rep.Passed && rep.QualityContract != nil, "restored quality report %s=%+v", id, rep)
	}

	h.at("rollback")
	rollbackPlanReq := client.PromotionPlanRequest{
		Action:           promotion.ActionRollback,
		Destination:      "validate@production",
		PromotionID:      promoted.ID,
		ValidationPolicy: promotion.PolicyRequire,
	}
	rollbackPlan, err := h.c.PlanRollback(rollbackPlanReq)
	h.noErr(err, "rollback plan")
	h.require(rollbackPlan.DryRun && rollbackPlan.Applyable && len(rollbackPlan.Blocking) == 0 &&
		rollbackPlan.Action == promotion.ActionRollback && rollbackPlan.RollbackOf == promoted.ID &&
		rollbackPlan.Source.Commit == first.validateOut &&
		rollbackPlan.ExpectedDestinationHead == second.validateOut &&
		rollbackPlan.ResultRevision == first.validateOut && rollbackPlan.PlanHash != "",
		"rollback plan=%+v", rollbackPlan)
	h.require(h.branchHead("validate", "production") == second.validateOut,
		"rollback plan mutated production head to %s", h.branchHead("validate", "production"))

	rollbackKey := "workflow-rollback-v2"
	rolledBack, err := h.c.RollbackPromotion(client.PromotionApplyRequest{
		Destination:             "validate@production",
		PromotionID:             promoted.ID,
		ExpectedDestinationHead: second.validateOut,
		ExpectedPlanHash:        rollbackPlan.PlanHash,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          rollbackKey,
	})
	h.noErr(err, "rollback apply")
	h.require(rolledBack.Status == promotion.StatusCompleted && rolledBack.Action == promotion.ActionRollback &&
		rolledBack.RollbackOf == promoted.ID && rolledBack.Result.Applied && rolledBack.Result.BranchMoved &&
		rolledBack.Result.FromHead == second.validateOut && rolledBack.Result.ToHead == first.validateOut &&
		rolledBack.Destination.PriorHead == second.validateOut && rolledBack.Destination.ResultingHead == first.validateOut &&
		rolledBack.ResultRevision == first.validateOut,
		"rollback record=%+v", rolledBack)
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"rollback production head=%s, want %s", h.branchHead("validate", "production"), first.validateOut)
	h.require(h.readFile(first.validateOut, "validation.json") == `{"model":"model=v1","status":"validated"}`+"\n",
		"rollback revision validation.json changed")
	h.require(h.branchHead("validate", "candidate") == second.validateOut,
		"rollback moved validate candidate head to %s", h.branchHead("validate", "candidate"))
	h.require(h.branchHead("ingest", "backfill") == backfillHead,
		"rollback moved backfill head to %s", h.branchHead("ingest", "backfill"))
	h.require(h.branchHead("train", replayRes.OutputBranch) == replayed.OutputCommit,
		"rollback moved replay head to %s", h.branchHead("train", replayRes.OutputBranch))
	rollbackReplay, err := h.c.RollbackPromotion(client.PromotionApplyRequest{
		Destination:             "validate@production",
		PromotionID:             promoted.ID,
		ExpectedDestinationHead: second.validateOut,
		ExpectedPlanHash:        rollbackPlan.PlanHash,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          rollbackKey,
	})
	h.noErr(err, "idempotent rollback apply")
	h.require(rollbackReplay.Replayed && rollbackReplay.ID == rolledBack.ID &&
		rollbackReplay.ResultRevision == rolledBack.ResultRevision,
		"rollback replay=%+v, want replayed %s", rollbackReplay, rolledBack.ID)
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"rollback retry moved production head to %s", h.branchHead("validate", "production"))

	h.at("gc")
	expectedModel := "model=v2\n"
	modelSum := sha256.Sum256([]byte(expectedModel))
	reachableSHA := hex.EncodeToString(modelSum[:])
	reachablePath := filepath.Join(h.state, "repos", ".objects", reachableSHA[:2], reachableSHA[2:])
	_, statErr := os.Stat(reachablePath)
	h.noErr(statErr, "reachable model object present before GC")
	orphanSHA := strings.Repeat("e", 64)
	orphanPath := writeObjectFixture(t, h.state, orphanSHA, 23)
	beforeGC := snapshotStateTree(t, h.state)

	gcPlan, err := h.c.GCPlan()
	h.noErr(err, "gc plan")
	h.require(gcPlan.DryRun && gcPlan.ReclaimableKnown && gcPlan.ActiveJobs == 0,
		"gc plan flags=%+v", gcPlan)
	h.require(len(gcPlan.BlobCandidates) == 1 && gcPlan.BlobCandidates[0].SHA == orphanSHA &&
		gcPlan.BlobCandidates[0].Bytes == 23 && gcPlan.BlobCandidates[0].Reason == "unreferenced",
		"gc plan blob candidates=%+v, want only orphan %s", gcPlan.BlobCandidates, orphanSHA)
	h.require(gcPlan.EstimatedBlobObjects == 1 && gcPlan.EstimatedBlobBytes == 23,
		"gc plan estimates=%+v", gcPlan)
	afterPlan := snapshotStateTree(t, h.state)
	h.require(len(beforeGC) == len(afterPlan), "gc plan changed state tree entries: before=%d after=%d", len(beforeGC), len(afterPlan))
	for path, sum := range beforeGC {
		h.require(afterPlan[path] == sum, "gc plan changed %s", path)
	}
	_, statErr = os.Stat(orphanPath)
	h.noErr(statErr, "gc plan removed orphan object")

	h.noErr(h.c.CollectGarbage(), "collect garbage")
	_, statErr = os.Stat(orphanPath)
	h.require(os.IsNotExist(statErr), "gc did not remove orphan object %s (err=%v)", orphanSHA, statErr)
	_, statErr = os.Stat(reachablePath)
	h.noErr(statErr, "gc removed reachable model object")
	afterGCPlan, err := h.c.GCPlan()
	h.noErr(err, "gc plan after collection")
	h.require(afterGCPlan.DryRun && afterGCPlan.ReclaimableKnown && len(afterGCPlan.BlobCandidates) == 0,
		"gc plan after collection=%+v, want no blob candidates", afterGCPlan)
	h.require(h.branchHead("validate", "production") == first.validateOut &&
		h.branchHead("validate", "candidate") == second.validateOut &&
		h.branchHead("ingest", "backfill") == backfillHead &&
		h.branchHead("train", replayRes.OutputBranch) == replayed.OutputCommit,
		"gc moved a branch head")
	for _, id := range []string{first.validateJob.ID, second.validateJob.ID, replayed.ID, finalBackfill.Items[0].JobID} {
		rec, rerr := h.d.loadJobRec(id)
		h.noErr(rerr, "load job "+id+" after GC")
		h.require(rec.State == stateSuccess && rec.OutputCommit != "", "job %s after GC=%+v", id, rec)
		rep, qerr := h.c.InspectJobQuality(id)
		if id != finalBackfill.Items[0].JobID {
			h.noErr(qerr, "inspect quality report "+id+" after GC")
			h.require(rep.Passed && rep.QualityContract != nil, "quality report %s after GC=%+v", id, rep)
		}
	}
	h.require(h.readFile(second.validateOut, "validation.json") == `{"model":"model=v2","status":"validated"}`+"\n",
		"gc broke promoted revision read")
	h.require(h.readFile(backfillHead, "sample.txt") == "v2\n", "gc broke backfill revision read")
	h.require(h.readFile(replayed.OutputCommit, "model.txt") == "model=v2\n", "gc broke replay revision read")
	h.noErr(h.c.Check(), "metadata check after GC")

	h.at("replay again")
	replayAgainRes, err := h.c.ReplayJob(second.validateJob.ID, false)
	h.noErr(err, "replay validate job after restore/rollback/GC")
	h.require(replayAgainRes.ReplayOf == second.validateJob.ID && replayAgainRes.Mode == client.ReplayModeFull &&
		replayAgainRes.JobID != "" && replayAgainRes.JobID != second.validateJob.ID &&
		!replayAgainRes.Deduplicated && replayAgainRes.OutputBranch == replayBranchFor(second.validateJob.ID) &&
		replayAgainRes.PlanComparison != nil && replayAgainRes.PlanComparison.Matches &&
		replayAgainRes.ExecutionPlan != nil && replayAgainRes.ExecutionPlan.Mode == string(execution.ModeReplay),
		"replay-again result=%+v", replayAgainRes)
	replayAgain := h.waitJobID(replayAgainRes.JobID)
	h.expectQuality(replayAgain, "minFiles", "requiredPaths")
	h.require(replayAgain.OutputCommit != "" && replayAgain.OutputCommit != second.validateOut,
		"replay-again output commit=%q, want distinct from original %q", replayAgain.OutputCommit, second.validateOut)
	h.require(h.readFile(replayAgain.OutputCommit, "model.txt") == "model=v2\n" &&
		h.readFile(replayAgain.OutputCommit, "validation.json") == `{"model":"model=v2","status":"validated"}`+"\n",
		"replay-again validate output changed: model=%q validation=%q",
		h.readFile(replayAgain.OutputCommit, "model.txt"), h.readFile(replayAgain.OutputCommit, "validation.json"))
	h.require(h.branchHead("validate", replayAgainRes.OutputBranch) == replayAgain.OutputCommit,
		"replay-again branch head=%s, want %s", h.branchHead("validate", replayAgainRes.OutputBranch), replayAgain.OutputCommit)
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"replay-again moved production head after rollback to %s", h.branchHead("validate", "production"))
	h.require(h.branchHead("validate", "candidate") == second.validateOut,
		"replay-again moved validate candidate head to %s", h.branchHead("validate", "candidate"))
	h.require(h.branchHead("train", replayRes.OutputBranch) == replayed.OutputCommit,
		"replay-again moved earlier replay branch head to %s", h.branchHead("train", replayRes.OutputBranch))
	replayAgainRec, err := h.d.loadJobRec(replayAgain.ID)
	h.noErr(err, "load replay-again job record")
	h.require(replayAgainRec.ReplayOf == second.validateJob.ID &&
		replayAgainRec.ReplayBranch == replayAgainRes.OutputBranch &&
		replayAgainRec.ExecutionPlan != nil && replayAgainRec.ExecutionPlan.Mode == execution.ModeReplay &&
		replayAgainRec.ExecutionPlan.ImageDigest != nil && *replayAgainRec.ExecutionPlan.ImageDigest == wfImageDigest &&
		replayAgainRec.Manifest != nil && replayAgainRec.Manifest.ReplayOf == second.validateJob.ID &&
		replayAgainRec.Manifest.Transform.Image == "alpine@"+wfImageDigest &&
		len(replayAgainRec.Manifest.Attempts) == 2,
		"replay-again job lineage/plan/manifest=%+v", replayAgainRec)
	h.waitQuiescent()
}
