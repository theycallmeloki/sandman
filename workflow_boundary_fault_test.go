package main

// Intermediate workflow boundary fault-injection harness
// (sandman-tkoj, M14 fourth-audit fault-injection qualification).
//
// It extends the long-chain workflow invariant harness with bounded,
// deterministic fault injection at every intermediate workflow boundary:
//
//   ingest -> train -> validate -> promote -> backfill -> backup ->
//   restore -> rollback -> GC
//
// Each stage injects a failure through a production fault seam or the
// filesystem fault harness, then verifies recovery/reconciliation,
// idempotent retry/restart, and preservation of the workflow invariants
// (branch heads, output bytes, quality evidence, job/backfill/promotion
// records, and metadata integrity). Failures are stage-labelled through
// workflowHarness.failf ("workflow invariant stage \"<stage>\": ...").

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/execution"
	"sandman/internal/promotion"
)

var errWorkflowBoundaryFault = errors.New("injected workflow boundary fault")

func (h *workflowHarness) setupWorkflow() {
	h.t.Helper()
	h.at("setup")
	h.noErr(h.c.CreateRepo("raw"), "create raw repo")
	h.createPipelines()
}

// startAt builds a fresh daemon over an existing state directory with the
// deterministic image digest and runs the production startup recovery
// sequence before replacing the harness endpoint. It deliberately keeps the
// caller's current stage label so failures remain attributed to the stage
// whose boundary fault is being recovered.
func (h *workflowHarness) startAt(state, name string) {
	h.t.Helper()
	d := propDaemon(h.t, state, name)
	d.runner = &reproRunner{processRunner: &processRunner{}, digest: wfImageDigest}
	h.noErr(d.ensureDerivedRepo("spec"), "startup spec repo")
	d.markStaleJobsFailed()
	d.runStartupRecovery()
	propDrainCleanup(h.t, d)
	h.setEndpoint(d, state)
}

func (h *workflowHarness) restart(name string) {
	h.t.Helper()
	h.startAt(h.state, name)
}

func (h *workflowHarness) jobsFor(pipeline, inputCommit string) []client.Job {
	h.t.Helper()
	var out []client.Job
	for _, j := range h.d.mustListJobs() {
		if j.Pipeline == pipeline && workflowContains(j.InputCommits, inputCommit) {
			out = append(out, j)
		}
	}
	return out
}

func (h *workflowHarness) delivery(repo, branch, commit string) commitDelivery {
	h.t.Helper()
	rec, ok := h.d.loadCommitDelivery(publicationKey(repo, branch, commit))
	h.require(ok, "delivery record %s@%s/%s missing", repo, branch, commit)
	return rec
}

func (h *workflowHarness) requireDeliveryDelivered(repo, branch, commit string) {
	h.t.Helper()
	rec := h.delivery(repo, branch, commit)
	h.require(rec.State == deliveryDelivered,
		"delivery %s@%s/%s state=%q, want delivered", repo, branch, commit, rec.State)
}

func (h *workflowHarness) requireDeliveryUnresolved(repo, branch, commit string) commitDelivery {
	h.t.Helper()
	rec := h.delivery(repo, branch, commit)
	h.require(rec.State != deliveryDelivered,
		"delivery %s@%s/%s already delivered across fault: %+v", repo, branch, commit, rec)
	return rec
}

func (h *workflowHarness) assertChainOutputs(raw client.Commit, ingestJob, trainJob, validateJob client.Job, sample string) {
	h.t.Helper()
	h.require(ingestJob.OutputCommit != "" && trainJob.OutputCommit != "" && validateJob.OutputCommit != "",
		"chain outputs missing: ingest=%q train=%q validate=%q",
		ingestJob.OutputCommit, trainJob.OutputCommit, validateJob.OutputCommit)
	h.require(h.branchHead("raw", "master") == raw.ID,
		"raw master head=%s, want %s", h.branchHead("raw", "master"), raw.ID)
	h.require(h.branchHead("ingest", "candidate") == ingestJob.OutputCommit,
		"ingest candidate head=%s, want %s", h.branchHead("ingest", "candidate"), ingestJob.OutputCommit)
	h.require(h.branchHead("train", "candidate") == trainJob.OutputCommit,
		"train candidate head=%s, want %s", h.branchHead("train", "candidate"), trainJob.OutputCommit)
	h.require(h.branchHead("validate", "candidate") == validateJob.OutputCommit,
		"validate candidate head=%s, want %s", h.branchHead("validate", "candidate"), validateJob.OutputCommit)
	h.require(h.readFile(ingestJob.OutputCommit, "sample.txt") == sample+"\n",
		"ingest output sample.txt=%q, want %q", h.readFile(ingestJob.OutputCommit, "sample.txt"), sample+"\n")
	h.require(h.readFile(trainJob.OutputCommit, "model.txt") == "model="+sample+"\n",
		"train output model.txt=%q", h.readFile(trainJob.OutputCommit, "model.txt"))
	h.require(h.readFile(validateJob.OutputCommit, "validation.json") ==
		`{"model":"model=`+sample+`","status":"validated"}`+"\n",
		"validate output validation.json=%q", h.readFile(validateJob.OutputCommit, "validation.json"))
}

func (h *workflowHarness) preparePromotionScenario() (workflowChainResult, workflowChainResult, client.PromotionPlan, client.PromotionPlanRequest) {
	h.t.Helper()
	h.setupWorkflow()
	first := h.runChain("v1", "v1")
	h.at("promote")
	h.noErr(h.c.CreateBranch("validate", "production", first.validateOut),
		"bootstrap validate@production at "+first.validateOut)
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"bootstrapped production head=%s, want %s", h.branchHead("validate", "production"), first.validateOut)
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
	h.require(plan.DryRun && plan.Applyable && len(plan.Blocking) == 0 &&
		plan.Source.Commit == second.validateOut &&
		plan.ExpectedDestinationHead == first.validateOut &&
		plan.ResultRevision == second.validateOut && plan.PlanHash != "",
		"promotion plan=%+v, want applyable v1->v2 plan", plan)
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"promotion plan mutated production head to %s", h.branchHead("validate", "production"))
	return first, second, plan, planReq
}

// TestWorkflowInvariantBoundaryFaults injects one bounded failure at each
// intermediate workflow boundary and verifies recovery, reconciliation,
// idempotent retry/restart, and invariant preservation. Each subtest names
// its stage and uses the shared workflowHarness stage-labelled failures.
func TestWorkflowInvariantBoundaryFaults(t *testing.T) {
	t.Run("ingest", func(t *testing.T) {
		h := newWorkflowHarness(t)
		h.setupWorkflow()
		h.at("ingest")
		faulted := make(chan struct{}, 1)
		h.d.runtime().publicationFault = func(step string, cm client.Commit) error {
			if step == publicationBeforeSubscriberJob+":ingest" && cm.Repo == "raw" {
				select {
				case faulted <- struct{}{}:
				default:
				}
				return errWorkflowBoundaryFault
			}
			return nil
		}
		raw := h.commit("raw", "master", "sample.txt", "v1\n", "ingest v1")
		h.awaitFault(faulted, "ingest")
		h.d.runtime().publicationFault = nil
		h.require(h.branchHead("raw", "master") == raw.ID,
			"raw head after boundary fault=%s, want %s", h.branchHead("raw", "master"), raw.ID)
		rec := h.requireDeliveryUnresolved("raw", "master", raw.ID)
		sub, ok := rec.Subscriber("ingest")
		h.require(ok && sub.State == subscriberFailed && sub.Attempts == 1 && sub.JobID == "",
			"ingest subscriber outcome=%+v (found %t), want failed first attempt", sub, ok)
		h.require(len(h.jobsFor("ingest", raw.ID)) == 0,
			"ingest job created despite injected subscriber fault: %+v", h.jobsFor("ingest", raw.ID))

		// Restart over the same durable state: startup reconciliation
		// retries the unresolved delivery and creates exactly one ingest
		// job, which then drives the rest of the chain once.
		h.restart("wf-ingest-restart")
		h.at("ingest")
		ingestJob := h.waitPipelineJob("ingest", raw.ID)
		h.expectQuality(ingestJob, "minFiles", "requiredPaths")
		trainJob := h.waitPipelineJob("train", ingestJob.OutputCommit)
		h.expectQuality(trainJob, "minFiles", "requiredPaths")
		validateJob := h.waitPipelineJob("validate", trainJob.OutputCommit)
		h.expectQuality(validateJob, "minFiles", "requiredPaths")
		h.assertChainOutputs(raw, ingestJob, trainJob, validateJob, "v1")
		h.requireDeliveryDelivered("raw", "master", raw.ID)
		h.waitQuiescent()

		// Repeated reconciliation is idempotent: no duplicate ingest job.
		h.d.reconcileCommitDeliveries()
		h.require(len(h.jobsFor("ingest", raw.ID)) == 1,
			"reconciliation duplicated ingest job: %+v", h.jobsFor("ingest", raw.ID))
		h.require(len(h.jobsFor("train", ingestJob.OutputCommit)) == 1,
			"reconciliation duplicated train job: %+v", h.jobsFor("train", ingestJob.OutputCommit))
		h.require(len(h.jobsFor("validate", trainJob.OutputCommit)) == 1,
			"reconciliation duplicated validate job: %+v", h.jobsFor("validate", trainJob.OutputCommit))
	})

	t.Run("train", func(t *testing.T) {
		h := newWorkflowHarness(t)
		h.setupWorkflow()
		h.at("train")
		faulted := make(chan struct{}, 1)
		h.d.runtime().publicationFault = func(step string, cm client.Commit) error {
			if step == publicationBeforeSubscriberJob+":validate" && cm.Repo == "train" {
				select {
				case faulted <- struct{}{}:
				default:
				}
				return errWorkflowBoundaryFault
			}
			return nil
		}
		raw := h.commit("raw", "master", "sample.txt", "v1\n", "ingest v1")
		ingestJob := h.waitPipelineJob("ingest", raw.ID)
		h.expectQuality(ingestJob, "minFiles", "requiredPaths")
		trainJob := h.waitPipelineJob("train", ingestJob.OutputCommit)
		h.awaitFault(faulted, "train")
		h.d.runtime().publicationFault = nil
		h.waitJobSettled(trainJob.ID)
		h.expectQuality(trainJob, "minFiles", "requiredPaths")
		h.require(trainJob.OutputCommit != "", "train job %s has no output commit", trainJob.ID)
		h.require(h.readFile(trainJob.OutputCommit, "model.txt") == "model=v1\n",
			"train output model.txt=%q", h.readFile(trainJob.OutputCommit, "model.txt"))
		h.require(h.branchHead("train", "candidate") == trainJob.OutputCommit,
			"train candidate head=%s, want %s", h.branchHead("train", "candidate"), trainJob.OutputCommit)
		rec := h.requireDeliveryUnresolved("train", "candidate", trainJob.OutputCommit)
		sub, ok := rec.Subscriber("validate")
		h.require(ok && sub.State == subscriberFailed && sub.Attempts == 1,
			"validate subscriber outcome=%+v (found %t), want failed first attempt", sub, ok)
		h.require(len(h.jobsFor("validate", trainJob.OutputCommit)) == 0,
			"validate job created despite injected subscriber fault: %+v", h.jobsFor("validate", trainJob.OutputCommit))

		h.restart("wf-train-restart")
		h.at("train")
		validateJob := h.waitPipelineJob("validate", trainJob.OutputCommit)
		h.expectQuality(validateJob, "minFiles", "requiredPaths")
		h.assertChainOutputs(raw, ingestJob, trainJob, validateJob, "v1")
		h.requireDeliveryDelivered("train", "candidate", trainJob.OutputCommit)
		h.waitQuiescent()
		h.d.reconcileCommitDeliveries()
		h.require(len(h.jobsFor("train", ingestJob.OutputCommit)) == 1,
			"reconciliation duplicated train job: %+v", h.jobsFor("train", ingestJob.OutputCommit))
		h.require(len(h.jobsFor("validate", trainJob.OutputCommit)) == 1,
			"reconciliation duplicated validate job: %+v", h.jobsFor("validate", trainJob.OutputCommit))
	})

	t.Run("validate", func(t *testing.T) {
		h := newWorkflowHarness(t)
		h.setupWorkflow()
		h.at("validate")
		faulted := make(chan struct{}, 1)
		h.d.runtime().publicationFault = func(step string, cm client.Commit) error {
			if step == publicationAfterDelivery && cm.Repo == "validate" {
				select {
				case faulted <- struct{}{}:
				default:
				}
				return errWorkflowBoundaryFault
			}
			return nil
		}
		raw := h.commit("raw", "master", "sample.txt", "v1\n", "ingest v1")
		ingestJob := h.waitPipelineJob("ingest", raw.ID)
		h.expectQuality(ingestJob, "minFiles", "requiredPaths")
		trainJob := h.waitPipelineJob("train", ingestJob.OutputCommit)
		h.expectQuality(trainJob, "minFiles", "requiredPaths")
		validateJob := h.waitPipelineJob("validate", trainJob.OutputCommit)
		h.awaitFault(faulted, "validate")
		h.d.runtime().publicationFault = nil
		h.waitJobSettled(validateJob.ID)
		h.expectQuality(validateJob, "minFiles", "requiredPaths")
		h.assertChainOutputs(raw, ingestJob, trainJob, validateJob, "v1")
		rec := h.requireDeliveryUnresolved("validate", "candidate", validateJob.OutputCommit)
		h.require(rec.State == deliveryDelivering,
			"validate delivery state=%q, want delivering after mid-delivery fault", rec.State)
		h.requireDeliveryDelivered("raw", "master", raw.ID)
		h.requireDeliveryDelivered("ingest", "candidate", ingestJob.OutputCommit)
		h.requireDeliveryDelivered("train", "candidate", trainJob.OutputCommit)

		h.restart("wf-validate-restart")
		h.at("validate")
		h.requireDeliveryDelivered("validate", "candidate", validateJob.OutputCommit)
		h.assertChainOutputs(raw, ingestJob, trainJob, validateJob, "v1")
		h.require(len(h.d.mustListJobs()) == 3,
			"validate boundary recovery created unexpected jobs: %+v", h.d.mustListJobs())
		h.d.reconcileCommitDeliveries()
		h.require(len(h.d.mustListJobs()) == 3,
			"repeated reconciliation created unexpected jobs: %+v", h.d.mustListJobs())
		h.waitQuiescent()
	})

	t.Run("promote", func(t *testing.T) {
		h := newWorkflowHarness(t)
		first, second, plan, _ := h.preparePromotionScenario()
		h.at("promote")
		applyReq := client.PromotionApplyRequest{
			Action:                  promotion.ActionPromote,
			Source:                  "validate@candidate",
			Destination:             "validate@production",
			ExpectedDestinationHead: first.validateOut,
			ExpectedSourceCommit:    second.validateOut,
			ExpectedPlanHash:        plan.PlanHash,
			ValidationPolicy:        promotion.PolicyRequire,
			IdempotencyKey:          "wf-boundary-promote",
		}
		promoID := promotion.PromotionID(applyReq.IdempotencyKey)
		seenStep := ""
		h.d.runtime().promotionFault = func(step string, rec client.PromotionRecord) error {
			if step == promotionFaultAfterCAS {
				seenStep = step
				return errWorkflowBoundaryFault
			}
			return nil
		}
		_, err := h.c.ApplyPromotion(applyReq)
		h.d.runtime().promotionFault = nil
		h.require(err != nil, "promotion apply succeeded across injected after-cas fault")
		h.require(seenStep == promotionFaultAfterCAS,
			"promotion fault did not fire at %s (got %q)", promotionFaultAfterCAS, seenStep)
		h.require(h.branchHead("validate", "production") == second.validateOut,
			"faulted promotion CAS did not move production head: head=%s want %s",
			h.branchHead("validate", "production"), second.validateOut)
		rec, ok, lerr := h.d.loadPromotionRecord(promoID)
		h.noErr(lerr, "load faulted promotion record")
		h.require(ok && rec.Status == promotion.StatusOpen,
			"faulted promotion record=%+v (found %t), want durable open intent", rec, ok)
		if drec, exists := h.d.loadCommitDelivery(publicationKey("validate", "production", second.validateOut)); exists {
			h.failf("promotion delivery exists before after-cas recovery: %+v", drec)
		}

		// Restart reconciles the open record against the live destination
		// head and finalizes the completed promotion + delivery once.
		h.restart("wf-promote-restart")
		h.at("promote")
		promoted, err := h.c.InspectPromotion(promoID)
		h.noErr(err, "inspect reconciled promotion")
		h.require(promoted.Status == promotion.StatusCompleted && promoted.Action == promotion.ActionPromote &&
			promoted.Result.Applied && promoted.Result.BranchMoved &&
			promoted.Result.FromHead == first.validateOut && promoted.Result.ToHead == second.validateOut &&
			promoted.Destination.ResultingHead == second.validateOut &&
			promoted.ResultRevision == second.validateOut &&
			promoted.RollbackRevision != nil && *promoted.RollbackRevision == first.validateOut &&
			promoted.Provenance.Complete && len(promoted.Provenance.ProducerJobs) == 1 &&
			promoted.Provenance.ProducerJobs[0].JobID == second.validateJob.ID &&
			promoted.Provenance.ProducerJobs[0].Eligible,
			"reconciled promotion record=%+v", promoted)
		h.require(h.branchHead("validate", "production") == second.validateOut,
			"reconciled production head=%s, want %s", h.branchHead("validate", "production"), second.validateOut)
		h.require(h.branchHead("validate", "candidate") == second.validateOut,
			"reconciled promotion moved candidate head to %s", h.branchHead("validate", "candidate"))
		h.require(promoted.Result.DeliveryKey != "", "reconciled promotion has no delivery key")
		h.requireDeliveryDelivered("validate", "production", second.validateOut)
		records, rerr := h.d.allPromotionRecords()
		h.noErr(rerr, "list promotion records")
		h.require(len(records) == 1, "promotion recovery created %d records, want 1", len(records))

		// Same-key retry after restart is an idempotent replay: no second
		// branch move, delivery, or audit record.
		replayed, err := h.c.ApplyPromotion(applyReq)
		h.noErr(err, "idempotent promotion retry after restart")
		h.require(replayed.Replayed && replayed.ID == promoted.ID &&
			replayed.Status == promotion.StatusCompleted &&
			replayed.ResultRevision == promoted.ResultRevision &&
			replayed.Result.DeliveryKey == promoted.Result.DeliveryKey,
			"promotion retry=%+v, want replayed %s", replayed, promoted.ID)
		h.require(h.branchHead("validate", "production") == second.validateOut,
			"promotion retry moved production head to %s", h.branchHead("validate", "production"))
		records, rerr = h.d.allPromotionRecords()
		h.noErr(rerr, "list promotion records after retry")
		h.require(len(records) == 1, "promotion retry created %d records, want 1", len(records))
		h.noErr(h.c.Check(), "metadata check after promotion boundary recovery")
		h.waitQuiescent()
	})

	t.Run("backfill", func(t *testing.T) {
		h := newWorkflowHarness(t)
		h.setupWorkflow()
		first := h.runChain("v1", "v1")
		second := h.runChain("v2", "v2")
		h.waitQuiescent()
		h.at("backfill")
		ingestCandidateHead := h.branchHead("ingest", "candidate")
		rawHead := h.branchHead("raw", "master")
		jobsBefore := len(h.d.mustListJobs())

		faultSeen := make(chan struct{}, 1)
		h.d.runtime().backfillFault = func(step string) error {
			if step == backfillFaultBeforeDispatch {
				select {
				case faultSeen <- struct{}{}:
				default:
				}
				return errWorkflowBoundaryFault
			}
			return nil
		}
		accepted, err := h.c.CreateBackfill(client.BackfillRequest{
			Repo:              "raw",
			Branches:          []string{"master"},
			From:              first.raw.ID,
			To:                second.raw.ID,
			MaxConcurrency:    1,
			DestinationBranch: "backfill",
			FailurePolicy:     client.BackfillFailureContinue,
		})
		h.noErr(err, "create backfill")
		h.require(accepted.SchemaVersion == client.BackfillSchemaVersion && accepted.ID != "" &&
			accepted.Progress.Total == 2 && len(accepted.Items) == 2,
			"accepted backfill=%+v", accepted)
		select {
		case <-faultSeen:
		case <-time.After(5 * time.Second):
			h.failf("backfill coordinator did not reach injected boundary")
		}
		h.waitBackfillCoordinatorStopped(accepted.ID)
		h.d.runtime().backfillFault = nil

		stalled, err := h.c.GetBackfill(accepted.ID)
		h.noErr(err, "inspect faulted backfill")
		h.require(stalled.State == client.BackfillStateRunning &&
			len(stalled.Items) == 2 && stalled.Progress.Pending == 2 &&
			stalled.Progress.Running == 0 && stalled.Progress.Success == 0,
			"faulted backfill=%+v, want durable accepted record with 2 pending items", stalled)
		h.require(len(h.d.mustListJobs()) == jobsBefore,
			"faulted backfill created jobs: before=%d after=%d", jobsBefore, len(h.d.mustListJobs()))
		h.require(h.branchHead("ingest", "candidate") == ingestCandidateHead &&
			h.branchHead("raw", "master") == rawHead,
			"faulted backfill moved source/candidate heads")

		// Restart resumes the durable accepted record and executes each
		// item exactly once with its frozen execution plan.
		h.restart("wf-backfill-restart")
		h.at("backfill")
		finalBackfill := h.waitBackfillTerminal(accepted.ID)
		h.require(finalBackfill.State == client.BackfillStateSucceeded &&
			finalBackfill.Progress.Total == 2 && finalBackfill.Progress.Success == 2 &&
			finalBackfill.Progress.Failure == 0 && finalBackfill.Progress.Pending == 0 &&
			finalBackfill.Progress.Running == 0,
			"backfill final=%+v", finalBackfill)
		h.require(len(finalBackfill.Items) == 2, "backfill items=%+v, want 2", finalBackfill.Items)
		wantRevisions := []string{first.raw.ID, second.raw.ID}
		var backfillHead string
		for i, item := range finalBackfill.Items {
			h.require(item.Pipeline == "ingest" && item.Revision == wantRevisions[i] &&
				item.Branch == "master" && item.DestinationBranch == "backfill" &&
				item.State == client.BackfillItemSuccess && item.JobID != "" && item.OutputCommit != "",
				"backfill item[%d]=%+v, want success for revision %s", i, item, wantRevisions[i])
			h.require(workflowContains(item.Provenance, wantRevisions[i]) &&
				workflowContains(item.Provenance, item.OutputCommit),
				"backfill item[%d] provenance=%v, want revision %s and output %s",
				i, item.Provenance, wantRevisions[i], item.OutputCommit)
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
				"backfill job %s plan=%+v, want backfill plan for %s",
				jobRec.ID, jobRec.ExecutionPlan, finalBackfill.ID)
			backfillHead = item.OutputCommit
		}
		h.require(h.branchHead("ingest", "backfill") == backfillHead,
			"ingest backfill head=%s, want %s", h.branchHead("ingest", "backfill"), backfillHead)
		h.require(h.readFile(backfillHead, "sample.txt") == "v2\n",
			"backfill destination head sample.txt=%q, want v2", h.readFile(backfillHead, "sample.txt"))
		h.require(h.branchHead("ingest", "candidate") == ingestCandidateHead,
			"backfill moved ingest candidate head from %s to %s",
			ingestCandidateHead, h.branchHead("ingest", "candidate"))
		h.require(h.branchHead("raw", "master") == rawHead,
			"backfill moved raw master head to %s", h.branchHead("raw", "master"))

		// A repeated resume/restart over the terminal record must not create
		// duplicate jobs or rewrite item identities.
		jobsAfter := len(h.d.mustListJobs())
		h.require(jobsAfter == jobsBefore+2,
			"backfill jobs=%d, want %d (two resumed items)", jobsAfter, jobsBefore+2)
		h.d.resumeBackfills()
		h.waitBackfillCoordinatorStopped(accepted.ID)
		h.restart("wf-backfill-restart-2")
		h.at("backfill")
		h.require(len(h.d.mustListJobs()) == jobsAfter,
			"re-resume/restart duplicated backfill jobs: before=%d after=%d", jobsAfter, len(h.d.mustListJobs()))
		stable, err := h.c.GetBackfill(accepted.ID)
		h.noErr(err, "inspect backfill after second restart")
		h.require(stable.State == client.BackfillStateSucceeded &&
			len(stable.Items) == 2 &&
			stable.Items[0].JobID == finalBackfill.Items[0].JobID &&
			stable.Items[1].JobID == finalBackfill.Items[1].JobID,
			"backfill changed across restart: %+v", stable)
		h.require(h.branchHead("ingest", "backfill") == backfillHead &&
			h.readFile(backfillHead, "sample.txt") == "v2\n",
			"backfill destination changed across restart")
		h.noErr(h.c.Check(), "metadata check after backfill boundary recovery")
		h.waitQuiescent()
	})

	t.Run("backup", func(t *testing.T) {
		h := newWorkflowHarness(t)
		h.setupWorkflow()
		first := h.runChain("v1", "v1")
		h.waitQuiescent()
		h.at("backup")
		jobsBefore := len(h.d.mustListJobs())
		rec := httptest.NewRecorder()
		fw := newFaultHTTPWriter(rec, 128, syscall.ENOSPC)
		err := h.d.backupH(fw, httptest.NewRequest("GET", "/api/v1/backup", nil))
		h.require(err != nil && errors.Is(err, syscall.ENOSPC),
			"backup across injected stream fault error=%v, want ENOSPC", err)
		h.require(fw.Written() > 0, "backup fault wrote no partial bytes")
		partial := rec.Body.Bytes()
		if _, verr := backup.Verify(bytes.NewReader(partial)); verr == nil {
			h.failf("truncated backup stream verified as a complete archive")
		}

		// The failed backup did not disturb live state.
		h.require(h.branchHead("raw", "master") == first.raw.ID &&
			h.branchHead("ingest", "candidate") == first.ingestOutput &&
			h.branchHead("train", "candidate") == first.trainOutput &&
			h.branchHead("validate", "candidate") == first.validateOut,
			"failed backup moved a branch head")
		h.require(len(h.d.mustListJobs()) == jobsBefore,
			"failed backup changed jobs: before=%d after=%d", jobsBefore, len(h.d.mustListJobs()))
		h.require(h.readFile(first.validateOut, "validation.json") ==
			`{"model":"model=v1","status":"validated"}`+"\n",
			"failed backup changed output bytes")
		h.noErr(h.c.Check(), "metadata check after failed backup")

		var archive bytes.Buffer
		h.noErr(h.c.Backup(&archive), "retry backup after stream fault")
		h.require(archive.Len() > 0, "retry backup archive is empty")
		verified, err := backup.Verify(bytes.NewReader(archive.Bytes()))
		h.noErr(err, "verify retry backup archive")
		h.require(verified != nil && verified.FileCount > 0 &&
			verified.Semantic != nil && verified.Semantic.Checked &&
			verified.Manifest != nil && len(verified.Manifest.Entries) == verified.FileCount,
			"verified retry backup=%+v", verified)
		entries := map[string]bool{}
		for _, e := range verified.Manifest.Entries {
			entries[e.Path] = true
		}
		for _, want := range []string{
			"jobs/" + first.ingestJob.ID + "/job.json",
			"jobs/" + first.validateJob.ID + "/job.json",
			"pipelines/ingest.json",
			"repos/validate/refs/candidate",
		} {
			h.require(entries[want], "retry backup manifest missing %q", want)
		}
		h.waitQuiescent()
	})

	t.Run("restore", func(t *testing.T) {
		h := newWorkflowHarness(t)
		h.setupWorkflow()
		first := h.runChain("v1", "v1")
		h.at("restore")
		h.noErr(h.c.CreateBranch("validate", "production", first.validateOut),
			"bootstrap production before backup")
		h.waitQuiescent()
		var archive bytes.Buffer
		h.noErr(h.c.Backup(&archive), "backup before restore fault")
		archivePath := filepath.Join(t.TempDir(), "wf-boundary-backup.tar.gz")
		h.noErr(os.WriteFile(archivePath, archive.Bytes(), 0o600), "write valid backup archive")
		raw, err := os.ReadFile(archivePath)
		h.noErr(err, "read valid backup archive")

		origState := h.state
		before := snapshotStateTree(t, origState)

		// Corrupt archive: verification fails before any target exists.
		corruptPath := filepath.Join(t.TempDir(), "corrupt-backup.tar.gz")
		h.noErr(os.WriteFile(corruptPath, raw[:len(raw)-24], 0o600), "write corrupt archive")
		corruptTarget := filepath.Join(t.TempDir(), "corrupt-target")
		corruptRes, err := backup.RunDrill(backup.DrillOptions{ArchivePath: corruptPath, TargetDir: corruptTarget})
		h.require(err != nil && corruptRes != nil && corruptRes.Status == "failed" &&
			corruptRes.ErrorCode == "verification_failed",
			"corrupt restore drill=%+v err=%v, want verification_failed", corruptRes, err)
		if _, statErr := os.Stat(corruptTarget); !os.IsNotExist(statErr) {
			h.failf("failed corruption drill created target %s", corruptTarget)
		}

		// Unavailable target path: validation refuses before extraction or
		// any write to the harness live state.
		hfs := newFSFaultHarness(t)
		blockedTarget := filepath.Join(t.TempDir(), "unavailable-target")
		blocked := hfs.UnavailableDir(blockedTarget)
		blockedRes, err := backup.RunDrill(backup.DrillOptions{ArchivePath: archivePath, TargetDir: blockedTarget})
		h.require(err != nil && blockedRes != nil && blockedRes.Status == "failed" &&
			blockedRes.ErrorCode == "invalid_target",
			"blocked-target restore drill=%+v err=%v, want invalid_target", blockedRes, err)
		if _, statErr := os.Stat(blockedTarget); statErr != nil {
			h.failf("blocked restore target disappeared: %v", statErr)
		}
		h.noErr(blocked.Release(), "release restore target fault")

		afterFaults := snapshotStateTree(t, origState)
		h.require(len(afterFaults) == len(before),
			"failed restore attempts changed live state entries: before=%d after=%d", len(before), len(afterFaults))
		for path, sum := range before {
			h.require(afterFaults[path] == sum, "failed restore attempt mutated live state %s", path)
		}

		// Retry restore into a fresh isolated target, then start a fresh
		// daemon over the restored state and pin every restored invariant.
		restoreDir := filepath.Join(t.TempDir(), "restored-state")
		drill, err := backup.RunDrill(backup.DrillOptions{
			ArchivePath: archivePath, TargetDir: restoreDir, Deep: true,
		})
		h.noErr(err, "retry restore drill")
		h.require(drill != nil && drill.Status == "success" && drill.FileCount > 0 &&
			drill.RestoredFiles == drill.FileCount && drill.StateInventoryOK && drill.SemanticChecked &&
			drill.RecordsChecked > 0 && len(drill.InvalidRecords) == 0,
			"retry restore drill result=%+v", drill)
		h.require(drill.DeepCheck != nil && drill.DeepCheck.Status == "passed" && drill.DeepCheck.Complete &&
			drill.DeepCheck.Summary.Violations == 0 && drill.DeepCheck.Summary.ChecksFailed == 0,
			"retry restore drill deep check=%+v", drill.DeepCheck)

		h.startAt(restoreDir, "wf-boundary-restored")
		h.at("restore")
		h.require(h.branchHead("raw", "master") == first.raw.ID &&
			h.branchHead("ingest", "candidate") == first.ingestOutput &&
			h.branchHead("train", "candidate") == first.trainOutput &&
			h.branchHead("validate", "candidate") == first.validateOut &&
			h.branchHead("validate", "production") == first.validateOut,
			"restored branch heads changed")
		h.require(h.readFile(first.ingestOutput, "sample.txt") == "v1\n" &&
			h.readFile(first.trainOutput, "model.txt") == "model=v1\n" &&
			h.readFile(first.validateOut, "validation.json") ==
				`{"model":"model=v1","status":"validated"}`+"\n",
			"restored output bytes changed")
		h.require(len(h.d.mustListJobs()) == 3,
			"restored daemon startup created unexpected jobs: %+v", h.d.mustListJobs())
		for _, job := range []client.Job{first.ingestJob, first.trainJob, first.validateJob} {
			restoredJob, ierr := h.c.InspectJob(job.ID)
			h.noErr(ierr, "inspect restored job "+job.ID)
			h.require(restoredJob.State == stateSuccess && restoredJob.OutputCommit == job.OutputCommit &&
				restoredJob.Quality != nil && restoredJob.Quality.Passed && restoredJob.Quality.ReportAvailable,
				"restored job %s=%+v", job.ID, restoredJob)
			rep, qerr := h.c.InspectJobQuality(job.ID)
			h.noErr(qerr, "inspect restored quality report "+job.ID)
			h.require(rep.Passed && rep.QualityContract != nil,
				"restored quality report %s=%+v", job.ID, rep)
		}
		h.noErr(h.c.Check(), "metadata check on restored daemon")
		h.waitQuiescent()
	})

	t.Run("rollback", func(t *testing.T) {
		h := newWorkflowHarness(t)
		first, second, plan, _ := h.preparePromotionScenario()
		h.at("promote")
		promoteReq := client.PromotionApplyRequest{
			Action:                  promotion.ActionPromote,
			Source:                  "validate@candidate",
			Destination:             "validate@production",
			ExpectedDestinationHead: first.validateOut,
			ExpectedSourceCommit:    second.validateOut,
			ExpectedPlanHash:        plan.PlanHash,
			ValidationPolicy:        promotion.PolicyRequire,
			IdempotencyKey:          "wf-boundary-promote-for-rollback",
		}
		promoted, err := h.c.ApplyPromotion(promoteReq)
		h.noErr(err, "promote before rollback boundary fault")
		h.require(promoted.Status == promotion.StatusCompleted && promoted.Result.BranchMoved &&
			promoted.ResultRevision == second.validateOut &&
			promoted.Destination.ResultingHead == second.validateOut,
			"pre-rollback promotion=%+v", promoted)
		h.require(h.branchHead("validate", "production") == second.validateOut,
			"production head before rollback=%s, want %s", h.branchHead("validate", "production"), second.validateOut)
		h.waitQuiescent()

		h.at("rollback")
		rollbackPlan, err := h.c.PlanRollback(client.PromotionPlanRequest{
			Action:           promotion.ActionRollback,
			Destination:      "validate@production",
			PromotionID:      promoted.ID,
			ValidationPolicy: promotion.PolicyRequire,
		})
		h.noErr(err, "rollback plan")
		h.require(rollbackPlan.DryRun && rollbackPlan.Applyable && len(rollbackPlan.Blocking) == 0 &&
			rollbackPlan.Action == promotion.ActionRollback && rollbackPlan.RollbackOf == promoted.ID &&
			rollbackPlan.ResultRevision == first.validateOut && rollbackPlan.PlanHash != "",
			"rollback plan=%+v", rollbackPlan)
		rollbackReq := client.PromotionApplyRequest{
			Destination:             "validate@production",
			PromotionID:             promoted.ID,
			ExpectedDestinationHead: second.validateOut,
			ExpectedPlanHash:        rollbackPlan.PlanHash,
			ValidationPolicy:        promotion.PolicyRequire,
			IdempotencyKey:          "wf-boundary-rollback",
		}
		rollbackID := promotion.PromotionID(rollbackReq.IdempotencyKey)
		seenStep := ""
		h.d.runtime().promotionFault = func(step string, rec client.PromotionRecord) error {
			if step == promotionFaultAfterCAS && rec.Action == promotion.ActionRollback {
				seenStep = step
				return errWorkflowBoundaryFault
			}
			return nil
		}
		_, err = h.c.RollbackPromotion(rollbackReq)
		h.d.runtime().promotionFault = nil
		h.require(err != nil, "rollback apply succeeded across injected after-cas fault")
		h.require(seenStep == promotionFaultAfterCAS,
			"rollback fault did not fire at %s (got %q)", promotionFaultAfterCAS, seenStep)
		h.require(h.branchHead("validate", "production") == first.validateOut,
			"faulted rollback CAS did not move production head: head=%s want %s",
			h.branchHead("validate", "production"), first.validateOut)
		rec, ok, lerr := h.d.loadPromotionRecord(rollbackID)
		h.noErr(lerr, "load faulted rollback record")
		h.require(ok && rec.Status == promotion.StatusOpen && rec.Action == promotion.ActionRollback &&
			rec.RollbackOf == promoted.ID,
			"faulted rollback record=%+v (found %t), want durable open rollback intent", rec, ok)

		h.restart("wf-rollback-restart")
		h.at("rollback")
		reconciled, err := h.c.InspectPromotion(rollbackID)
		h.noErr(err, "inspect reconciled rollback")
		h.require(reconciled.Status == promotion.StatusCompleted && reconciled.Action == promotion.ActionRollback &&
			reconciled.RollbackOf == promoted.ID && reconciled.Result.Applied && reconciled.Result.BranchMoved &&
			reconciled.Result.FromHead == second.validateOut && reconciled.Result.ToHead == first.validateOut &&
			reconciled.Destination.ResultingHead == first.validateOut &&
			reconciled.ResultRevision == first.validateOut,
			"reconciled rollback=%+v", reconciled)
		h.require(h.branchHead("validate", "production") == first.validateOut,
			"reconciled production head=%s, want %s", h.branchHead("validate", "production"), first.validateOut)
		h.require(h.branchHead("validate", "candidate") == second.validateOut,
			"rollback moved validate candidate head to %s", h.branchHead("validate", "candidate"))
		h.require(h.branchHead("raw", "master") == second.raw.ID,
			"rollback moved raw master head to %s", h.branchHead("raw", "master"))
		h.require(h.readFile(first.validateOut, "validation.json") ==
			`{"model":"model=v1","status":"validated"}`+"\n",
			"rollback revision validation.json changed")
		h.requireDeliveryDelivered("validate", "production", second.validateOut)

		replayed, err := h.c.RollbackPromotion(rollbackReq)
		h.noErr(err, "idempotent rollback retry after restart")
		h.require(replayed.Replayed && replayed.ID == reconciled.ID &&
			replayed.Status == promotion.StatusCompleted &&
			replayed.ResultRevision == reconciled.ResultRevision,
			"rollback retry=%+v, want replayed %s", replayed, reconciled.ID)
		h.require(h.branchHead("validate", "production") == first.validateOut,
			"rollback retry moved production head to %s", h.branchHead("validate", "production"))
		records, rerr := h.d.allPromotionRecords()
		h.noErr(rerr, "list promotion records after rollback recovery")
		h.require(len(records) == 2,
			"rollback recovery produced %d promotion records, want 2 (promote + rollback)", len(records))
		h.noErr(h.c.Check(), "metadata check after rollback boundary recovery")
		h.waitQuiescent()
	})

	t.Run("gc", func(t *testing.T) {
		h := newWorkflowHarness(t)
		h.setupWorkflow()
		first := h.runChain("v1", "v1")
		h.waitQuiescent()
		h.at("gc")
		orphanSHA := strings.Repeat("e", 64)
		orphanPath := writeObjectFixture(t, h.state, orphanSHA, 23)
		modelSum := sha256.Sum256([]byte("model=v1\n"))
		reachableSHA := hex.EncodeToString(modelSum[:])
		reachablePath := filepath.Join(h.state, "repos", ".objects", reachableSHA[:2], reachableSHA[2:])
		if _, statErr := os.Stat(reachablePath); statErr != nil {
			h.failf("reachable model object present before GC: %v", statErr)
		}
		jobPath := filepath.Join(h.state, "jobs", first.validateJob.ID, "job.json")
		if _, statErr := os.Stat(jobPath); statErr != nil {
			h.failf("validate job record present before GC fault: %v", statErr)
		}
		jobCountBefore := len(h.d.mustListJobs())

		hfs := newFSFaultHarness(t)
		unreadable := hfs.UnreadableMetadata(jobPath)
		beforePlan := snapshotStateTree(t, h.state)
		plan, err := h.c.GCPlan()
		h.noErr(err, "gc plan with unreadable job evidence")
		h.require(plan.DryRun && !plan.ReclaimableKnown && len(plan.BlobCandidates) == 0,
			"gc plan with unreadable evidence=%+v, want dry-run unknown with no candidates", plan)
		noteFound := false
		for _, note := range plan.Notes {
			if strings.Contains(note, "unreadable") {
				noteFound = true
				break
			}
		}
		h.require(noteFound, "gc plan with unreadable evidence missing unreadable note: %+v", plan.Notes)
		afterPlan := snapshotStateTree(t, h.state)
		h.require(len(afterPlan) == len(beforePlan),
			"gc plan with unreadable evidence changed state entries: before=%d after=%d", len(beforePlan), len(afterPlan))
		for path, sum := range beforePlan {
			h.require(afterPlan[path] == sum, "gc plan mutated %s while evidence unreadable", path)
		}
		if _, statErr := os.Stat(orphanPath); statErr != nil {
			h.failf("gc plan removed orphan object while evidence unreadable: %v", statErr)
		}

		err = h.c.CollectGarbage()
		h.require(err != nil && strings.Contains(strings.ToLower(err.Error()), "unreadable"),
			"gc succeeded over unreadable job evidence: err=%v", err)
		if _, statErr := os.Stat(orphanPath); statErr != nil {
			h.failf("refused gc removed orphan object: %v", statErr)
		}
		if _, statErr := os.Stat(reachablePath); statErr != nil {
			h.failf("refused gc removed reachable object: %v", statErr)
		}
		h.require(h.branchHead("raw", "master") == first.raw.ID &&
			h.branchHead("ingest", "candidate") == first.ingestOutput &&
			h.branchHead("train", "candidate") == first.trainOutput &&
			h.branchHead("validate", "candidate") == first.validateOut,
			"refused gc moved a branch head")
		h.noErr(unreadable.Release(), "release unreadable job evidence fault")

		plan, err = h.c.GCPlan()
		h.noErr(err, "gc plan after evidence repair")
		h.require(plan.DryRun && plan.ReclaimableKnown &&
			len(plan.BlobCandidates) == 1 && plan.BlobCandidates[0].SHA == orphanSHA &&
			plan.BlobCandidates[0].Bytes == 23 && plan.BlobCandidates[0].Reason == "unreferenced",
			"gc plan after repair=%+v, want only orphan %s", plan, orphanSHA)
		h.noErr(h.c.CollectGarbage(), "collect garbage after evidence repair")
		if _, statErr := os.Stat(orphanPath); !os.IsNotExist(statErr) {
			h.failf("gc did not remove orphan object %s (err=%v)", orphanSHA, statErr)
		}
		if _, statErr := os.Stat(reachablePath); statErr != nil {
			h.failf("gc removed reachable model object: %v", statErr)
		}
		h.require(h.branchHead("raw", "master") == first.raw.ID &&
			h.branchHead("ingest", "candidate") == first.ingestOutput &&
			h.branchHead("train", "candidate") == first.trainOutput &&
			h.branchHead("validate", "candidate") == first.validateOut,
			"gc after repair moved a branch head")
		h.require(len(h.d.mustListJobs()) == jobCountBefore,
			"gc after repair changed jobs: before=%d after=%d", jobCountBefore, len(h.d.mustListJobs()))
		h.require(h.readFile(first.trainOutput, "model.txt") == "model=v1\n" &&
			h.readFile(first.validateOut, "validation.json") ==
				`{"model":"model=v1","status":"validated"}`+"\n",
			"gc after repair broke output reads")
		rep, qerr := h.c.InspectJobQuality(first.validateJob.ID)
		h.noErr(qerr, "inspect quality after GC")
		h.require(rep.Passed && rep.QualityContract != nil, "quality after GC=%+v", rep)
		h.noErr(h.c.Check(), "metadata check after GC")
		planAfter, err := h.c.GCPlan()
		h.noErr(err, "gc plan after collection")
		h.require(planAfter.DryRun && planAfter.ReclaimableKnown && len(planAfter.BlobCandidates) == 0,
			"gc plan after collection=%+v, want no blob candidates", planAfter)
		h.noErr(h.c.CollectGarbage(), "idempotent repeated garbage collection")
		h.waitQuiescent()
	})
}

func (h *workflowHarness) waitBackfillTerminal(id string) client.BackfillRecord {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last client.BackfillRecord
	for time.Now().Before(deadline) {
		rec, err := h.c.GetBackfill(id)
		h.noErr(err, "get backfill "+id)
		last = rec
		if rec.State == client.BackfillStateSucceeded ||
			rec.State == client.BackfillStateFailed ||
			rec.State == client.BackfillStateCancelled {
			return rec
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.failf("backfill %s did not become terminal (last=%+v)", id, last)
	return client.BackfillRecord{}
}

func (h *workflowHarness) waitBackfillCoordinatorStopped(id string) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	key := backfillCoordKey(h.d, id)
	for {
		backfillStateMu.Lock()
		active := backfillRunningIDs[key]
		backfillStateMu.Unlock()
		if !active {
			return
		}
		if time.Now().After(deadline) {
			h.failf("backfill %s coordinator did not stop after injected fault", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
