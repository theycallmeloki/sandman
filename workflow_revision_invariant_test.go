package main

// Retained-revision, provenance, and restore invariants (sandman-xfa2).
//
// This companion to the long-chain workflow harness asserts the durable
// properties that must hold across retention and backup/restore:
//
//   - retained revisions stay readable after retention prunes scratch/logs
//     and unreferenced blobs;
//   - reverse provenance is complete and attribution binds each revision to
//     its producer, frozen inputs, and expected quality evidence;
//   - a quality-rejected revision never auto-promotes or moves the output
//     branch, and an explicit promotion of it is refused;
//   - replay is output/file/plan equivalent to the original job;
//   - restoring a backup does not duplicate completed operations (promotion,
//     backfill, replay), and same-key retries replay without side effects.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/execution"
	"sandman/internal/promotion"
	"sandman/internal/provenance"
	"sandman/internal/quality"
)

type workflowRevisionExpectation struct {
	label       string
	repo        string
	commit      string
	pipeline    string
	jobID       string
	inputCommit string
	mode        string
	replayOf    string
	backfillID  string
	files       map[string]string
}

func workflowIngestFiles(v string) map[string]string {
	return map[string]string{
		"sample.txt":  v + "\n",
		"ingest.json": `{"ingested":"` + v + `"}` + "\n",
	}
}

func workflowTrainFiles(v string) map[string]string {
	return map[string]string{
		"model.txt":    "model=" + v + "\n",
		"metrics.json": `{"schema":1,"model":"` + v + `"}` + "\n",
	}
}

func workflowValidateFiles(v string) map[string]string {
	return map[string]string{
		"model.txt":       "model=" + v + "\n",
		"validation.json": `{"model":"model=` + v + `","status":"validated"}` + "\n",
	}
}

func workflowFileHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func (h *workflowHarness) expectFiles(commit string, want map[string]string) {
	h.t.Helper()
	files, err := h.c.ListFiles(commit)
	h.noErr(err, "list files for "+commit)
	h.require(len(files) == len(want), "commit %s has %d file(s), want %d: %+v", commit, len(files), len(want), files)
	byPath := map[string]client.FileInfo{}
	for _, f := range files {
		byPath[f.Path] = f
	}
	for path, content := range want {
		info, ok := byPath[path]
		h.require(ok, "commit %s missing file %q (files=%+v)", commit, path, files)
		h.require(info.Size == uint64(len(content)) && info.Hash == workflowFileHash(content),
			"commit %s file %q metadata=%+v, want size %d hash %s", commit, path, info, len(content), workflowFileHash(content))
		got, gerr := h.c.GetFile(commit, path)
		h.noErr(gerr, "get "+path+" from "+commit)
		h.require(string(got) == content, "commit %s file %q=%q, want %q", commit, path, string(got), content)
	}
}

func workflowHasProducerQuality(reasons []provenance.Reason, code string) bool {
	for _, r := range reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

func workflowHasSourceCommitment(commitments []provenance.SourceCommitment, commit string) bool {
	for _, c := range commitments {
		if c.Commit == commit && c.Kind == "input" {
			return true
		}
	}
	return false
}

func (h *workflowHarness) expectExternalRevision(repo, commit string) {
	h.t.Helper()
	rev, err := h.d.LookupProvenance(context.Background(), repo, commit, provenance.LookupOptions{})
	h.noErr(err, "lookup external provenance "+repo+"/"+commit)
	h.require(rev.Found && rev.External && rev.Classification == provenance.ClassificationExternal &&
		!rev.ProductionEligible && len(rev.Producers) == 0 &&
		rev.CommitRecord.Finished && rev.CommitRecord.ProvenanceComplete &&
		rev.Complete && len(rev.Gaps) == 0,
		"external provenance %s/%s = found=%t external=%t classification=%s eligible=%t producers=%d commit=%+v complete=%t gaps=%+v",
		repo, commit, rev.Found, rev.External, rev.Classification, rev.ProductionEligible, len(rev.Producers), rev.CommitRecord, rev.Complete, rev.Gaps)
}

func (h *workflowHarness) expectRetainedRevision(exp workflowRevisionExpectation) {
	h.t.Helper()
	// Readable bytes and exact file set.
	h.expectFiles(exp.commit, exp.files)
	commit, err := h.c.InspectCommit(exp.commit)
	h.noErr(err, "inspect commit "+exp.commit)
	h.require(commit.Repo == exp.repo && commit.Finished && !commit.Empty,
		"retained commit %s (%s) = repo=%s finished=%t empty=%t", exp.label, exp.commit, commit.Repo, commit.Finished, commit.Empty)
	h.require(workflowContains(commit.Provenance, exp.inputCommit),
		"%s commit %s provenance=%v, want input %s", exp.label, exp.commit, commit.Provenance, exp.inputCommit)

	// Live/historical job and expected quality evidence.
	job, err := h.c.InspectJob(exp.jobID)
	h.noErr(err, "inspect job "+exp.jobID)
	h.expectQuality(job, "minFiles", "requiredPaths")
	h.require(job.Pipeline == exp.pipeline && job.OutputCommit == exp.commit,
		"%s job %s = pipeline %s output %s, want %s/%s", exp.label, job.ID, job.Pipeline, job.OutputCommit, exp.pipeline, exp.commit)
	rep, err := h.c.InspectJobQuality(exp.jobID)
	h.noErr(err, "inspect quality report "+exp.jobID)
	h.require(rep.Passed && rep.JobID == exp.jobID && rep.Pipeline == exp.pipeline &&
		rep.OutputCommit == exp.commit && rep.QualityContract != nil &&
		rep.QualityContract.Required && rep.QualityContract.Outcome == "passed" &&
		rep.QualityContract.JobID == exp.jobID && rep.QualityContract.OutputCommit == exp.commit,
		"%s quality report %s = %+v contract=%+v", exp.label, exp.jobID, rep, rep.QualityContract)

	// Reverse provenance must be complete and attribute the revision to the
	// exact producer job, frozen input, and passing quality evidence.
	rev, err := h.d.LookupProvenance(context.Background(), exp.repo, exp.commit, provenance.LookupOptions{})
	h.noErr(err, "lookup provenance "+exp.repo+"/"+exp.commit)
	h.require(rev.Found && !rev.External && rev.Complete && len(rev.Gaps) == 0,
		"%s provenance %s/%s = found=%t external=%t complete=%t gaps=%+v", exp.label, exp.repo, exp.commit, rev.Found, rev.External, rev.Complete, rev.Gaps)
	h.require(rev.Classification == provenance.ClassificationProductionReady && rev.ProductionEligible &&
		rev.AssessmentOrigin == provenance.OriginPersisted && len(rev.AssessmentIDs) == 1 && len(rev.AssessmentHashes) == 1,
		"%s provenance classification=%s eligible=%t origin=%s ids=%v hashes=%v",
		exp.label, rev.Classification, rev.ProductionEligible, rev.AssessmentOrigin, rev.AssessmentIDs, rev.AssessmentHashes)
	h.require(rev.CommitRecord.Finished && rev.CommitRecord.Lifecycle == client.CommitLifecycleFinished &&
		rev.CommitRecord.ManagedJobID == exp.jobID && rev.CommitRecord.ProvenanceComplete &&
		workflowContains(rev.CommitRecord.Provenance, exp.inputCommit),
		"%s commit record = %+v, want finished managed by %s with input %s", exp.label, rev.CommitRecord, exp.jobID, exp.inputCommit)
	entries, derr := provenance.DecodeFile(h.d.provenanceIndexPath())
	h.noErr(derr, "decode provenance index for "+exp.label)
	entry, ok := entries[provenance.Key(exp.repo, exp.commit)]
	h.require(ok && entry.RecordHash != "", "%s provenance index entry missing for %s/%s", exp.label, exp.repo, exp.commit)
	h.require(entry.EvidenceDigests.Commit != nil && len(entry.EvidenceDigests.Producers) == 1,
		"%s evidence digests = %+v, want commit and one producer", exp.label, entry.EvidenceDigests)
	pd := entry.EvidenceDigests.Producers[0]
	h.require(pd.Subject == exp.jobID && pd.Job != nil && pd.Manifest != nil && pd.QualityReport != nil &&
		pd.Assessment != nil && pd.PipelineVersion != nil,
		"%s producer digests = %+v, want job/manifest/quality/assessment/pipelineVersion anchors", exp.label, pd)

	h.require(len(rev.Producers) == 1, "%s producers=%+v, want exactly producer %s", exp.label, rev.Producers, exp.jobID)
	p := rev.Producers[0]
	h.require(p.Kind == "job" && p.JobID == exp.jobID && p.Pipeline == exp.pipeline &&
		p.OutputCommit == exp.commit && p.State == stateSuccess,
		"%s producer = kind:%s job:%s pipeline:%s output:%s state:%s", exp.label, p.Kind, p.JobID, p.Pipeline, p.OutputCommit, p.State)
	h.require(p.ManifestAvailable && p.ManifestID != "" && p.ManifestDigest != nil &&
		p.PipelineVersionAvailable && p.PipelineVersionDigest != nil &&
		p.ExecutionPlanAvailable && p.ExecutionPlanMode == exp.mode && p.ExecutionPlanHash != "",
		"%s producer evidence = manifest:%t/%s/%v pipelineVersion:%t/%v plan:%t/%s/%s",
		exp.label, p.ManifestAvailable, p.ManifestID, p.ManifestDigest,
		p.PipelineVersionAvailable, p.PipelineVersionDigest, p.ExecutionPlanAvailable, p.ExecutionPlanMode, p.ExecutionPlanHash)
	h.require(p.ImageDigest != nil && *p.ImageDigest == wfImageDigest,
		"%s producer image digest = %v, want %s", exp.label, p.ImageDigest, wfImageDigest)
	h.require(p.ReplayOf == exp.replayOf && p.BackfillID == exp.backfillID,
		"%s producer lineage replayOf=%q backfillId=%q, want %q/%q", exp.label, p.ReplayOf, p.BackfillID, exp.replayOf, exp.backfillID)
	h.require(workflowContains(p.InputCommits, exp.inputCommit) &&
		workflowHasSourceCommitment(p.SourceCommitments, exp.inputCommit),
		"%s producer inputs=%v commitments=%+v, want frozen input %s", exp.label, p.InputCommits, p.SourceCommitments, exp.inputCommit)
	h.require(p.Outcome.Execution == "success" && p.Outcome.DataQuality == "passed" && p.Outcome.Publication == "published",
		"%s producer outcome = %+v", exp.label, p.Outcome)
	h.require(p.Quality.EvidenceState == "passed" && p.Quality.Required && p.Quality.Declared &&
		p.Quality.ContractRequired && p.Quality.ContractOutcome == "passed" &&
		p.Quality.ReportAvailable && p.Quality.ProtectedMirrorAvailable &&
		p.Quality.PolicyHash != nil && p.Quality.ReportHash != nil && len(p.Quality.FailedChecks) == 0,
		"%s producer quality evidence = %+v", exp.label, p.Quality)
	h.require(p.Assessment.Available && p.Assessment.Origin == provenance.OriginPersisted &&
		p.Assessment.Classification == provenance.ClassificationProductionReady && p.Assessment.ProductionEligible &&
		p.Assessment.ID != "" && p.Assessment.AssessmentHash != "",
		"%s producer assessment = %+v", exp.label, p.Assessment)
}

func (h *workflowHarness) expectRejectedRevision(job client.Job) {
	h.t.Helper()
	h.waitJobSettled(job.ID)
	h.require(job.State == stateFailure, "rejected job %s state=%q, want failure", job.ID, job.State)
	h.require(job.OutputCommit != "", "rejected job %s has no output commit for provenance check", job.ID)
	h.require(job.Quality != nil && job.Quality.State == client.QualityStateFailed &&
		!job.Quality.Passed && !job.Quality.Quarantined && job.Quality.ReportAvailable,
		"rejected job %s quality = %+v", job.ID, job.Quality)
	h.require(job.QualityReport != nil && !job.QualityReport.Passed &&
		job.QualityReport.JobID == job.ID && job.QualityReport.OutputCommit == job.OutputCommit &&
		job.QualityReport.QualityContract != nil && job.QualityReport.QualityContract.Outcome == "failed",
		"rejected job %s report = %+v", job.ID, job.QualityReport)
	failedCheck := false
	for _, chk := range job.QualityReport.Checks {
		if chk.Name == "requiredPaths" && !chk.Passed {
			failedCheck = true
		}
	}
	h.require(failedCheck, "rejected job %s report checks=%+v, want failed requiredPaths", job.ID, job.QualityReport.Checks)
	h.require(job.Outcome != nil && job.Outcome.Execution == "failure" &&
		job.Outcome.DataQuality == "rejected" && job.Outcome.Publication != "published",
		"rejected job %s outcome = %+v", job.ID, job.Outcome)

	commit, err := h.c.InspectCommit(job.OutputCommit)
	h.noErr(err, "inspect rejected output commit "+job.OutputCommit)
	h.require(commit.Finished && commit.Lifecycle == client.CommitLifecycleAbandoned &&
		commit.ManagedJobID == job.ID && commit.LifecycleReason != "",
		"rejected output commit %s = %+v, want abandoned managed commit", job.OutputCommit, commit)

	rev, err := h.d.LookupProvenance(context.Background(), "release", job.OutputCommit, provenance.LookupOptions{})
	h.noErr(err, "lookup rejected provenance "+job.OutputCommit)
	h.require(rev.Found && !rev.External && rev.Classification == provenance.ClassificationQualityRejected &&
		!rev.ProductionEligible && len(rev.Producers) == 1,
		"rejected provenance = found=%t external=%t classification=%s eligible=%t producers=%d",
		rev.Found, rev.External, rev.Classification, rev.ProductionEligible, len(rev.Producers))
	p := rev.Producers[0]
	h.require(p.JobID == job.ID && p.State == stateFailure &&
		p.Quality.EvidenceState == "failed" && p.Quality.ReportAvailable &&
		p.Quality.ProtectedMirrorAvailable && p.Assessment.Available &&
		p.Assessment.Classification == provenance.ClassificationQualityRejected &&
		!p.Assessment.ProductionEligible &&
		p.Outcome.OutputCommitLifecycle == client.CommitLifecycleAbandoned &&
		workflowHasProducerQuality(p.Assessment.Reasons, "quality_rejected"),
		"rejected producer = %+v", p)
}

func (h *workflowHarness) expectJobAttribution(job client.Job, wantPipelineVersion int) {
	h.t.Helper()
	u := job.Usage
	h.require(u != nil, "job %s has no usage attribution", job.ID)
	h.require(u.SchemaVersion == client.UsageSchemaVersion && u.Provenance.Measured &&
		len(u.Provenance.Sources) > 0 && len(u.Provenance.Notes) > 0,
		"job %s usage provenance = %+v", job.ID, u.Provenance)
	h.require(u.WallSeconds > 0 && u.ExecutionSeconds > 0 && u.ProcessSeconds > 0,
		"job %s usage timings = %+v", job.ID, u)
	if u.CPU.Measured {
		h.require(u.CPU.Seconds != nil && u.CPU.Source == "runner_process_cpu_time",
			"job %s measured cpu attribution = %+v", job.ID, u.CPU)
	} else {
		h.require(u.CPU.Seconds == nil && u.CPU.Source == "unavailable",
			"job %s unknown cpu attribution fabricated a measurement: %+v", job.ID, u.CPU)
	}
	h.require(u.CPU.ProcessSeconds == u.ProcessSeconds && u.CPU.ProcessSeconds > 0,
		"job %s cpu/process seconds = %+v vs %v", job.ID, u.CPU, u.ProcessSeconds)
	imageRefOK := u.Hardware.Image == "alpine:3.21" || u.Hardware.Image == "alpine@"+wfImageDigest
	h.require(imageRefOK && u.Hardware.ImageDigest != nil &&
		*u.Hardware.ImageDigest == wfImageDigest && u.Hardware.PipelineVersion == wantPipelineVersion &&
		u.Hardware.Worker != "",
		"job %s hardware attribution = %+v", job.ID, u.Hardware)
	h.require(u.InputTransferredBytes > 0 && u.IncrementalStorageBytes > 0 && u.Rate == nil,
		"job %s usage transfer/storage/rate = input=%d storage=%d rate=%v",
		job.ID, u.InputTransferredBytes, u.IncrementalStorageBytes, u.Rate)
}

func workflowJobIDs(jobs []client.Job) []string {
	ids := make([]string, 0, len(jobs))
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	sort.Strings(ids)
	return ids
}

func TestWorkflowInvariantRetainedRevisionsAndProvenance(t *testing.T) {
	h := newWorkflowHarness(t)

	h.at("setup")
	h.noErr(h.c.CreateRepo("raw"), "create raw repo")
	h.noErr(h.c.CreateRepo("guardraw"), "create guard raw repo")
	h.noErr(h.c.CreateRepo("release"), "create release repo")
	releaseSeed := h.commit("release", "production", "seed.txt", "seed\n", "seed production")
	h.createPipelines()
	h.noErr(h.c.CreatePipeline(client.Pipeline{
		Name: "release",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf 'should-not-publish\n' > "$OUT/result.txt"`},
		},
		Input:        &client.Input{Name: "raw", Repo: "guardraw", Branch: "master", Glob: "/"},
		OutputBranch: "production",
		Quality:      json.RawMessage(`{"requiredPaths":["missing.txt"],"quarantine":{"enabled":false}}`),
	}), "create rejecting release pipeline")
	guardInput := h.commit("guardraw", "master", "input.txt", "reject\n", "reject input")

	// A quality-rejected revision must never auto-promote or advance its
	// output branch (even when that branch is production).
	h.at("reject")
	rejected := h.waitPipelineJob("release", guardInput.ID)
	h.expectRejectedRevision(rejected)
	h.require(h.branchHead("release", "production") == releaseSeed.ID,
		"rejected job moved release@production to %s, want seed %s", h.branchHead("release", "production"), releaseSeed.ID)
	h.require(h.readFile(releaseSeed.ID, "seed.txt") == "seed\n", "rejected job changed production seed content")
	beforeRejectApply, err := h.c.ListPromotions("", "", 0)
	h.noErr(err, "list promotions before rejected apply")
	h.require(len(beforeRejectApply.Promotions) == 0, "rejected job auto-created promotion record(s): %+v", beforeRejectApply.Promotions)

	rejectPlan, err := h.c.PromotePlan(client.PromotionPlanRequest{
		Action:           promotion.ActionPromote,
		Source:           "release@" + rejected.OutputCommit,
		Destination:      "release@production",
		ValidationPolicy: promotion.PolicyRequire,
	})
	h.noErr(err, "plan promotion of rejected revision")
	h.require(!rejectPlan.Applyable && rejectPlan.Validation.Outcome == promotion.OutcomeFailed &&
		len(rejectPlan.Blocking) > 0 && len(rejectPlan.Provenance.ProducerJobs) == 1 &&
		rejectPlan.Provenance.SourceCommit == rejected.OutputCommit,
		"rejected promotion plan = applyable=%t validation=%+v blocking=%+v provenance=%+v",
		rejectPlan.Applyable, rejectPlan.Validation, rejectPlan.Blocking, rejectPlan.Provenance)
	pj := rejectPlan.Provenance.ProducerJobs[0]
	h.require(pj.JobID == rejected.ID && !pj.Eligible && pj.State == stateFailure &&
		pj.QualityState == "failed" && len(pj.BlockingReasons) > 0,
		"rejected promotion producer = %+v", pj)
	rejectKey := "xfa2-rejected-promotion"
	_, err = h.c.ApplyPromotion(client.PromotionApplyRequest{
		Action:                  promotion.ActionPromote,
		Source:                  "release@" + rejected.OutputCommit,
		Destination:             "release@production",
		ExpectedDestinationHead: releaseSeed.ID,
		ExpectedSourceCommit:    rejected.OutputCommit,
		ExpectedPlanHash:        rejectPlan.PlanHash,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          rejectKey,
	})
	h.require(err != nil, "apply of rejected revision succeeded")
	var promoErr *client.PromotionError
	h.require(errors.As(err, &promoErr) && promoErr.Code == "validation_failed",
		"rejected promotion apply error = %v, want validation_failed", err)
	rejectRecord, err := h.c.GetPromotionByKey(rejectKey)
	h.noErr(err, "inspect rejected promotion record")
	h.require(rejectRecord.Status == promotion.StatusRejected && !rejectRecord.Result.Applied &&
		!rejectRecord.Result.BranchMoved && rejectRecord.Result.FromHead == releaseSeed.ID &&
		rejectRecord.Result.ToHead == releaseSeed.ID && rejectRecord.Error != nil,
		"rejected promotion record = %+v", rejectRecord)
	h.require(h.branchHead("release", "production") == releaseSeed.ID,
		"rejected promotion apply moved release@production to %s", h.branchHead("release", "production"))

	first := h.runChain("v1", "v1")

	// Bootstrap validate@production at v1, then run v2 and promote it.
	h.noErr(h.c.CreateBranch("validate", "production", first.validateOut),
		"bootstrap validate@production at "+first.validateOut)
	second := h.runChain("v2", "v2")
	h.require(h.branchHead("release", "production") == releaseSeed.ID,
		"rejected pipeline moved release@production to %s", h.branchHead("release", "production"))
	h.require(h.branchHead("validate", "production") == first.validateOut,
		"production advanced before promotion: head=%s, want %s", h.branchHead("validate", "production"), first.validateOut)
	h.waitQuiescent()

	h.at("promote")
	plan, err := h.c.PromotePlan(client.PromotionPlanRequest{
		Action:           promotion.ActionPromote,
		Source:           "validate@candidate",
		Destination:      "validate@production",
		ValidationPolicy: promotion.PolicyRequire,
	})
	h.noErr(err, "promotion plan v2")
	h.require(plan.DryRun && plan.Applyable && len(plan.Blocking) == 0 &&
		plan.Provenance.Complete && len(plan.Provenance.ProducerJobs) == 1 &&
		plan.Provenance.ProducerJobs[0].JobID == second.validateJob.ID &&
		plan.Provenance.ProducerJobs[0].Eligible && len(plan.Provenance.Unavailable) == 0 &&
		plan.Source.Commit == second.validateOut && plan.ExpectedDestinationHead == first.validateOut &&
		plan.RollbackRevision != nil && *plan.RollbackRevision == first.validateOut &&
		plan.Validation.Policy == promotion.PolicyRequire && plan.Validation.Outcome == promotion.OutcomePassed &&
		len(plan.Validation.Checks) > 0 && plan.PlanHash != "",
		"promotion plan = %+v", plan)
	for _, chk := range plan.Validation.Checks {
		h.require(chk.Required && chk.Status == promotion.OutcomePassed,
			"promotion validation check %s = required:%t status:%s reason:%s", chk.ID, chk.Required, chk.Status, chk.Reason)
	}
	promoteID := "xfa2-promote-v2"
	promoteReq := client.PromotionApplyRequest{
		Action:                  promotion.ActionPromote,
		Source:                  "validate@candidate",
		Destination:             "validate@production",
		ExpectedDestinationHead: first.validateOut,
		ExpectedSourceCommit:    second.validateOut,
		ExpectedPlanHash:        plan.PlanHash,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          promoteID,
	}
	promoted, err := h.c.ApplyPromotion(promoteReq)
	h.noErr(err, "promotion apply v2")
	h.require(promoted.Status == promotion.StatusCompleted && promoted.Action == promotion.ActionPromote &&
		promoted.Result.Applied && promoted.Result.BranchMoved &&
		promoted.Result.FromHead == first.validateOut && promoted.Result.ToHead == second.validateOut &&
		promoted.Destination.PriorHead == first.validateOut && promoted.Destination.ResultingHead == second.validateOut &&
		promoted.ResultRevision == second.validateOut &&
		promoted.RollbackRevision != nil && *promoted.RollbackRevision == first.validateOut &&
		promoted.Provenance.Complete && len(promoted.Provenance.Unavailable) == 0 &&
		len(promoted.Provenance.ProducerJobs) == 1 &&
		promoted.Provenance.ProducerJobs[0].JobID == second.validateJob.ID &&
		promoted.Provenance.ProducerJobs[0].Eligible &&
		promoted.Provenance.ProducerJobs[0].QualityState == "passed",
		"promotion record = %+v", promoted)
	h.require(h.branchHead("validate", "production") == second.validateOut,
		"production head=%s, want promoted %s", h.branchHead("validate", "production"), second.validateOut)

	h.at("backfill")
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
	h.require(backfillRec.ID != "" && backfillRec.Progress.Total == 2 && len(backfillRec.Items) == 2,
		"accepted backfill = %+v", backfillRec)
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
	h.require(finalBackfill.State == client.BackfillStateSucceeded && finalBackfill.Progress.Total == 2 &&
		finalBackfill.Progress.Success == 2 && finalBackfill.Progress.Failure == 0 &&
		finalBackfill.Progress.Pending == 0 && finalBackfill.Progress.Running == 0 &&
		len(finalBackfill.Items) == 2,
		"backfill final = %+v", finalBackfill)
	var backfillHead string
	for i, item := range finalBackfill.Items {
		wantRev := first.raw.ID
		wantFiles := workflowIngestFiles("v1")
		if i == 1 {
			wantRev = second.raw.ID
			wantFiles = workflowIngestFiles("v2")
		}
		h.require(item.Pipeline == "ingest" && item.Revision == wantRev && item.Branch == "master" &&
			item.DestinationBranch == "backfill" && item.State == client.BackfillItemSuccess &&
			item.JobID != "" && item.OutputCommit != "" &&
			workflowContains(item.Provenance, wantRev) && workflowContains(item.Provenance, item.OutputCommit),
			"backfill item[%d] = %+v, want success for %s", i, item, wantRev)
		jobRec, rerr := h.d.loadJobRec(item.JobID)
		h.noErr(rerr, "load backfill job "+item.JobID)
		h.require(jobRec.ExecutionPlan != nil && jobRec.ExecutionPlan.Mode == execution.ModeBackfill &&
			jobRec.ExecutionPlan.BackfillID == finalBackfill.ID &&
			jobRec.ExecutionPlan.OutputBranch == "backfill",
			"backfill job %s plan=%+v", jobRec.ID, jobRec.ExecutionPlan)
		backfillJob, err := h.c.InspectJob(item.JobID)
		h.noErr(err, "inspect backfill job "+item.JobID)
		h.expectQuality(backfillJob, "minFiles", "requiredPaths")
		h.expectFiles(item.OutputCommit, wantFiles)
		backfillHead = item.OutputCommit
	}
	h.require(h.branchHead("ingest", "backfill") == backfillHead,
		"ingest backfill head=%s, want %s", h.branchHead("ingest", "backfill"), backfillHead)
	h.require(h.branchHead("ingest", "candidate") == second.ingestOutput,
		"backfill moved ingest candidate head to %s", h.branchHead("ingest", "candidate"))

	h.at("replay")
	replayRes, err := h.c.ReplayJob(second.trainJob.ID, false)
	h.noErr(err, "replay train job")
	h.require(replayRes.ReplayOf == second.trainJob.ID && replayRes.Mode == client.ReplayModeFull &&
		replayRes.JobID != "" && replayRes.JobID != second.trainJob.ID &&
		replayRes.OutputBranch == replayBranchFor(second.trainJob.ID) && !replayRes.Deduplicated &&
		replayRes.PlanComparison != nil && replayRes.PlanComparison.Matches &&
		len(replayRes.PlanComparison.Mismatches) == 0 &&
		replayRes.ExecutionPlan != nil && replayRes.ExecutionPlan.Mode == string(execution.ModeReplay) &&
		replayRes.ExecutionPlanHash != "",
		"replay result = %+v", replayRes)
	replayed := h.waitJobID(replayRes.JobID)
	h.expectQuality(replayed, "minFiles", "requiredPaths")
	h.require(replayed.OutputCommit != "" && replayed.OutputCommit != second.trainOutput,
		"replay output commit=%q, want distinct from original %q", replayed.OutputCommit, second.trainOutput)
	h.expectFiles(replayed.OutputCommit, workflowTrainFiles("v2"))
	h.expectFiles(second.trainOutput, workflowTrainFiles("v2"))
	h.require(h.branchHead("train", replayRes.OutputBranch) == replayed.OutputCommit,
		"train replay branch head=%s, want %s", h.branchHead("train", replayRes.OutputBranch), replayed.OutputCommit)
	h.require(h.branchHead("train", "candidate") == second.trainOutput,
		"replay moved train candidate head to %s", h.branchHead("train", "candidate"))

	originalRec, err := h.d.loadJobRec(second.trainJob.ID)
	h.noErr(err, "load original train job record")
	replayRec, err := h.d.loadJobRec(replayed.ID)
	h.noErr(err, "load replay train job record")
	h.require(replayRec.ReplayOf == second.trainJob.ID && replayRec.ReplayMode == client.ReplayModeFull &&
		replayRec.ReplayBranch == replayRes.OutputBranch &&
		replayRec.ExecutionPlan != nil && replayRec.ExecutionPlan.Mode == execution.ModeReplay &&
		replayRec.ExecutionPlan.OutputBranch == replayRes.OutputBranch &&
		replayRec.ExecutionPlan.ImageDigest != nil && *replayRec.ExecutionPlan.ImageDigest == wfImageDigest &&
		replayRec.Manifest != nil && replayRec.Manifest.ReplayOf == second.trainJob.ID &&
		replayRec.Manifest.ReplayBranch == replayRes.OutputBranch &&
		replayRec.Manifest.Transform.Image == "alpine@"+wfImageDigest &&
		len(replayRec.Manifest.Attempts) == 2,
		"replay job lineage/plan/manifest=%+v plan=%+v manifest=%+v", replayRec, replayRec.ExecutionPlan, replayRec.Manifest)
	h.require(reflect.DeepEqual(replayRec.InputCommits, originalRec.InputCommits) &&
		replayRec.InputBindingVersion == originalRec.InputBindingVersion &&
		reflect.DeepEqual(replayRec.InputBindings, originalRec.InputBindings),
		"replay input bindings=%v/%d/%+v, want original %v/%d/%+v",
		replayRec.InputCommits, replayRec.InputBindingVersion, replayRec.InputBindings,
		originalRec.InputCommits, originalRec.InputBindingVersion, originalRec.InputBindings)

	// Replay equivalence: the reproducibility manifest's frozen intent and
	// observed datum summary match the original, and both output trees are
	// byte-identical (verified above).
	origExport, err := h.c.GetJobReproduce(second.trainJob.ID)
	h.noErr(err, "export original reproduce manifest")
	replayExport, err := h.c.GetJobReproduce(replayed.ID)
	h.noErr(err, "export replay reproduce manifest")
	om, rm := origExport.Manifest, replayExport.Manifest
	h.require(len(origExport.MissingFields) == 0 && len(replayExport.MissingFields) == 0,
		"reproduce missing fields original=%v replay=%v", origExport.MissingFields, replayExport.MissingFields)
	origTransform, replayTransform := om.Transform, rm.Transform
	origTransform.Image, origTransform.Hash = "", ""
	replayTransform.Image, replayTransform.Hash = "", ""
	h.require(om.Pipeline == rm.Pipeline && om.PipelineVersion == rm.PipelineVersion &&
		om.InputBindingVersion == rm.InputBindingVersion &&
		reflect.DeepEqual(om.Inputs, rm.Inputs) &&
		reflect.DeepEqual(om.InputCommits, rm.InputCommits) &&
		om.Image == "alpine:3.21" && rm.Image == "alpine@"+wfImageDigest &&
		om.ImageDigest != nil && rm.ImageDigest != nil &&
		*om.ImageDigest == *rm.ImageDigest && *rm.ImageDigest == wfImageDigest &&
		reflect.DeepEqual(origTransform, replayTransform) &&
		om.Datums.Count == rm.Datums.Count && om.Datums.Processed == rm.Datums.Processed &&
		om.Datums.Failed == rm.Datums.Failed && om.Datums.Skipped == rm.Datums.Skipped,
		"replay manifest differs from original:\noriginal=%+v\nreplay=%+v", om, rm)
	origChecks, replayChecks := map[string]bool{}, map[string]bool{}
	for _, chk := range second.trainJob.QualityReport.Checks {
		origChecks[chk.Name] = chk.Passed
	}
	for _, chk := range replayed.QualityReport.Checks {
		replayChecks[chk.Name] = chk.Passed
	}
	h.require(reflect.DeepEqual(origChecks, replayChecks) && len(replayChecks) == 2,
		"replay quality checks=%v, want original %v", replayChecks, origChecks)
	trainUsage := workflowTrainFiles("v2")
	for path, content := range trainUsage {
		h.require(h.readFile(replayed.OutputCommit, path) == content &&
			h.readFile(second.trainOutput, path) == content,
			"replay output %q is not byte-identical to original", path)
	}

	// Repeating the replay request is deduplicated to the same job.
	reattempt, err := h.c.ReplayJob(second.trainJob.ID, false)
	h.noErr(err, "repeat replay request")
	h.require(reattempt.Deduplicated && reattempt.JobID == replayed.ID &&
		reattempt.OutputCommit == replayed.OutputCommit,
		"repeat replay = %+v, want deduplicated %s", reattempt, replayed.ID)

	h.waitQuiescent()

	// Attribution: per-job usage, live pipeline cumulative usage (historical
	// executions excluded), and usage report rows match the durable jobs.
	h.at("attribution")
	for _, tc := range []struct {
		job   client.Job
		ver   int
		label string
	}{
		{second.ingestJob, 1, "ingest-v2"},
		{second.trainJob, 1, "train-v2"},
		{second.validateJob, 1, "validate-v2"},
		{replayed, 1, "replay-train"},
	} {
		job, err := h.c.InspectJob(tc.job.ID)
		h.noErr(err, "inspect "+tc.label)
		h.expectJobAttribution(job, tc.ver)
	}
	for _, item := range finalBackfill.Items {
		job, err := h.c.InspectJob(item.JobID)
		h.noErr(err, "inspect backfill job "+item.JobID)
		h.expectJobAttribution(job, 1)
	}
	for _, name := range []string{"ingest", "train", "validate"} {
		info, err := h.c.InspectPipeline(name)
		h.noErr(err, "inspect pipeline "+name)
		h.require(info.Usage != nil && info.Usage.SchemaVersion == client.UsageSchemaVersion &&
			info.Usage.Jobs == 2 && info.Usage.ExecutionSeconds > 0 && info.Usage.WallSeconds > 0 &&
			info.Usage.CPUKnownJobs <= info.Usage.Jobs &&
			info.Usage.InputTransferredBytes > 0 && info.Usage.IncrementalStorageBytes > 0 &&
			info.Usage.LastUsage != nil,
			"pipeline %s usage = %+v, want 2 live jobs (historical excluded)", name, info.Usage)
	}
	usageReport, err := h.c.UsageReport(client.UsageQuery{})
	h.noErr(err, "usage report")
	h.require(usageReport.SchemaVersion == client.UsageReportSchemaVersion &&
		usageReport.MissingUsageCount == 0 && usageReport.JobsCount == len(usageReport.Jobs) &&
		usageReport.Totals.UsageJobs == usageReport.JobsCount &&
		usageReport.Totals.MeasuredJobs == usageReport.Totals.UsageJobs &&
		usageReport.Totals.InputTransferredBytes > 0 && usageReport.Totals.IncrementalStorageBytes > 0,
		"usage report totals = jobs=%d missing=%d totals=%+v", usageReport.JobsCount, usageReport.MissingUsageCount, usageReport.Totals)
	usageJobs := map[string]client.UsageReportJob{}
	for _, row := range usageReport.Jobs {
		usageJobs[row.ID] = row
		h.require(row.UsageKnown && row.Usage != nil && row.Usage.SchemaVersion == client.UsageSchemaVersion,
			"usage report job %s missing usage", row.ID)
	}
	for _, id := range []string{
		second.ingestJob.ID, second.trainJob.ID, second.validateJob.ID,
		replayed.ID, finalBackfill.Items[0].JobID, finalBackfill.Items[1].JobID,
	} {
		row, ok := usageJobs[id]
		h.require(ok && row.Usage != nil, "usage report missing job %s", id)
	}
	h.require(!usageJobs[second.validateJob.ID].Historical && !usageJobs[second.trainJob.ID].Historical &&
		usageJobs[replayed.ID].Historical && usageJobs[finalBackfill.Items[0].JobID].Historical &&
		usageJobs[finalBackfill.Items[1].JobID].Historical,
		"usage report historical flags: live=%t/%t replay=%t backfill=%t/%t",
		usageJobs[second.validateJob.ID].Historical, usageJobs[second.trainJob.ID].Historical,
		usageJobs[replayed.ID].Historical, usageJobs[finalBackfill.Items[0].JobID].Historical,
		usageJobs[finalBackfill.Items[1].JobID].Historical)
	var ingestRow *client.UsageReportPipeline
	for i := range usageReport.Pipelines {
		if usageReport.Pipelines[i].Pipeline == "ingest" {
			ingestRow = &usageReport.Pipelines[i]
			break
		}
	}
	h.require(ingestRow != nil && ingestRow.LiveJobs == 2 && ingestRow.HistoricalJobs == 2 &&
		ingestRow.JobsCount == 4 && ingestRow.LiveUsage != nil && ingestRow.LiveUsage.Jobs == 2,
		"usage report ingest pipeline = %+v", ingestRow)

	storageBefore, err := h.c.Storage()
	h.noErr(err, "storage report before retention")
	assertBreakdownReconciles(t, "storage before retention/byRepository", storageBefore.Attribution.ByRepository, storageBefore)
	assertBreakdownReconciles(t, "storage before retention/byPipeline", storageBefore.Attribution.ByPipeline, storageBefore)
	repoAttrs := map[string]client.StorageAttributionEntry{}
	for _, e := range storageBefore.Attribution.ByRepository.Entries {
		repoAttrs[e.Name] = e
	}
	pipeAttrs := map[string]client.StorageAttributionEntry{}
	for _, e := range storageBefore.Attribution.ByPipeline.Entries {
		pipeAttrs[e.Name] = e
	}
	for _, repo := range []string{"raw", "ingest", "train", "validate"} {
		e, ok := repoAttrs[repo]
		h.require(ok && e.Commits > 0 && e.LogicalBytes > 0, "repository attribution missing %s: %+v", repo, e)
	}
	for _, pipe := range []string{"ingest", "train", "validate"} {
		e, ok := pipeAttrs[pipe]
		h.require(ok && e.LogicalBytes > 0, "pipeline attribution missing %s: %+v", pipe, e)
	}

	// Complete retained-revision expectations across live, backfill, and
	// replay executions.
	h.at("retained-revisions")
	revisions := []workflowRevisionExpectation{
		{label: "ingest-v1", repo: "ingest", commit: first.ingestOutput, pipeline: "ingest", jobID: first.ingestJob.ID, inputCommit: first.raw.ID, mode: string(execution.ModeNormal), files: workflowIngestFiles("v1")},
		{label: "ingest-v2", repo: "ingest", commit: second.ingestOutput, pipeline: "ingest", jobID: second.ingestJob.ID, inputCommit: second.raw.ID, mode: string(execution.ModeNormal), files: workflowIngestFiles("v2")},
		{label: "train-v1", repo: "train", commit: first.trainOutput, pipeline: "train", jobID: first.trainJob.ID, inputCommit: first.ingestOutput, mode: string(execution.ModeNormal), files: workflowTrainFiles("v1")},
		{label: "train-v2", repo: "train", commit: second.trainOutput, pipeline: "train", jobID: second.trainJob.ID, inputCommit: second.ingestOutput, mode: string(execution.ModeNormal), files: workflowTrainFiles("v2")},
		{label: "validate-v1", repo: "validate", commit: first.validateOut, pipeline: "validate", jobID: first.validateJob.ID, inputCommit: first.trainOutput, mode: string(execution.ModeNormal), files: workflowValidateFiles("v1")},
		{label: "validate-v2", repo: "validate", commit: second.validateOut, pipeline: "validate", jobID: second.validateJob.ID, inputCommit: second.trainOutput, mode: string(execution.ModeNormal), files: workflowValidateFiles("v2")},
		{label: "backfill-ingest-v1", repo: "ingest", commit: finalBackfill.Items[0].OutputCommit, pipeline: "ingest", jobID: finalBackfill.Items[0].JobID, inputCommit: first.raw.ID, mode: string(execution.ModeBackfill), backfillID: finalBackfill.ID, files: workflowIngestFiles("v1")},
		{label: "backfill-ingest-v2", repo: "ingest", commit: finalBackfill.Items[1].OutputCommit, pipeline: "ingest", jobID: finalBackfill.Items[1].JobID, inputCommit: second.raw.ID, mode: string(execution.ModeBackfill), backfillID: finalBackfill.ID, files: workflowIngestFiles("v2")},
		{label: "replay-train-v2", repo: "train", commit: replayed.OutputCommit, pipeline: "train", jobID: replayed.ID, inputCommit: second.ingestOutput, mode: string(execution.ModeReplay), replayOf: second.trainJob.ID, files: workflowTrainFiles("v2")},
	}
	rawRevisions := []workflowRevisionExpectation{
		{label: "raw-v1", repo: "raw", commit: first.raw.ID, files: map[string]string{"sample.txt": "v1\n"}},
		{label: "raw-v2", repo: "raw", commit: second.raw.ID, files: map[string]string{"sample.txt": "v2\n"}},
	}
	for _, exp := range rawRevisions {
		h.expectFiles(exp.commit, exp.files)
		h.expectExternalRevision(exp.repo, exp.commit)
	}
	for _, exp := range revisions {
		h.expectRetainedRevision(exp)
	}

	// Retention: prune scratch/logs at an aggressive age and collect an
	// unreferenced orphan blob, then prove retained revisions and evidence
	// are still readable and complete.
	h.at("retention")
	headsBefore := map[string]string{
		"raw@master":                      h.branchHead("raw", "master"),
		"ingest@candidate":                h.branchHead("ingest", "candidate"),
		"ingest@backfill":                 h.branchHead("ingest", "backfill"),
		"train@candidate":                 h.branchHead("train", "candidate"),
		"train@" + replayRes.OutputBranch: h.branchHead("train", replayRes.OutputBranch),
		"validate@candidate":              h.branchHead("validate", "candidate"),
		"validate@production":             h.branchHead("validate", "production"),
		"release@production":              h.branchHead("release", "production"),
	}
	h.d.jobRetention = time.Millisecond
	h.d.jobViewRetention = time.Millisecond
	h.d.configureLogs(func(c *logConfig) { c.Retention = time.Millisecond })
	time.Sleep(5 * time.Millisecond)

	orphanSHA := strings.Repeat("9", 64)
	orphanPath := writeObjectFixture(t, h.state, orphanSHA, 17)
	staleLog := filepath.Join(h.state, "logs", "xfa2-stale.jsonl")
	writeStorageFixture(t, staleLog, 13, time.Now().Add(-48*time.Hour))
	retentionPlan, err := h.c.RetentionPlan()
	h.noErr(err, "retention plan")
	removedCats := map[string]int{}
	for _, c := range retentionPlan.Categories {
		removedCats[c.Name] = c.Remove
	}
	h.require(removedCats["unreferenced_blobs"] == 1 && removedCats["logs"] >= 1 &&
		retentionPlan.TotalRemove >= 2,
		"retention plan categories=%+v, want orphan blob and stale log removable", retentionPlan.Categories)
	_, err = os.Stat(orphanPath)
	h.noErr(err, "retention plan removed orphan blob")
	_, err = os.Stat(staleLog)
	h.noErr(err, "retention plan removed stale log")
	retentionRes, err := h.c.ApplyRetention(true)
	h.noErr(err, "retention apply")
	h.require(retentionRes.Applied && len(retentionRes.Errors) == 0 && retentionRes.TotalRemoved >= 2,
		"retention apply result = %+v", retentionRes)
	_, statErr := os.Stat(orphanPath)
	h.require(os.IsNotExist(statErr), "retention apply kept orphan blob %s (err=%v)", orphanSHA, statErr)
	_, statErr = os.Stat(staleLog)
	h.require(os.IsNotExist(statErr), "retention apply kept stale log %s (err=%v)", staleLog, statErr)
	for ref, want := range headsBefore {
		repo, branch, _ := strings.Cut(ref, "@")
		h.require(h.branchHead(repo, branch) == want,
			"retention moved branch %s to %s, want %s", ref, h.branchHead(repo, branch), want)
	}
	for _, exp := range rawRevisions {
		h.expectFiles(exp.commit, exp.files)
		h.expectExternalRevision(exp.repo, exp.commit)
	}
	for _, exp := range revisions {
		h.expectRetainedRevision(exp)
	}
	// Protected quality mirrors survived retention even if job sidecars or
	// scratch changed.
	for _, exp := range revisions {
		h.require(qualityProtectedReportExists(h.state, exp.jobID),
			"protected quality evidence missing for %s after retention", exp.label)
	}
	gcAfterRetention, err := h.c.GCPlan()
	h.noErr(err, "gc plan after retention")
	h.require(gcAfterRetention.DryRun && gcAfterRetention.ReclaimableKnown &&
		len(gcAfterRetention.BlobCandidates) == 0,
		"gc plan after retention = %+v, want no unreferenced blob candidates", gcAfterRetention)
	storageAfter, err := h.c.Storage()
	h.noErr(err, "storage report after retention")
	assertBreakdownReconciles(t, "storage after retention/byRepository", storageAfter.Attribution.ByRepository, storageAfter)
	assertBreakdownReconciles(t, "storage after retention/byPipeline", storageAfter.Attribution.ByPipeline, storageAfter)

	h.waitQuiescent()
	originalJobs := workflowJobIDs(h.d.mustListJobs())
	originalPromotions, err := h.c.ListPromotions("", "", 0)
	h.noErr(err, "list promotions before backup")
	originalPromotionIDs := make([]string, 0, len(originalPromotions.Promotions))
	for _, rec := range originalPromotions.Promotions {
		originalPromotionIDs = append(originalPromotionIDs, rec.ID)
	}
	sort.Strings(originalPromotionIDs)
	h.require(len(originalPromotionIDs) == 2,
		"promotions before backup = %v, want rejected + completed records", originalPromotionIDs)

	h.at("backup-restore")
	var archive bytes.Buffer
	h.noErr(h.c.Backup(&archive), "backup")
	h.require(archive.Len() > 0, "backup archive is empty")
	verified, err := backup.Verify(bytes.NewReader(archive.Bytes()))
	h.noErr(err, "verify backup archive")
	h.require(verified != nil && verified.FileCount > 0 && verified.Semantic != nil && verified.Semantic.Checked &&
		verified.Manifest != nil && len(verified.Manifest.Entries) == verified.FileCount,
		"verified backup = %+v", verified)
	entries := map[string]bool{}
	for _, e := range verified.Manifest.Entries {
		entries[e.Path] = true
	}
	for _, want := range []string{
		"promotions/" + promoted.ID + ".json",
		"promotions/" + rejectRecord.ID + ".json",
		"jobs/" + second.validateJob.ID + "/job.json",
		"jobs/" + replayed.ID + "/job.json",
		"jobs/" + finalBackfill.Items[0].JobID + "/job.json",
		"repos/validate/refs/production",
		"repos/ingest/refs/backfill",
	} {
		h.require(entries[want], "backup manifest missing %q", want)
	}
	archivePath := filepath.Join(t.TempDir(), "xfa2-retained.tar.gz")
	h.noErr(os.WriteFile(archivePath, archive.Bytes(), 0o600), "write backup archive")

	restoreDir := filepath.Join(t.TempDir(), "restored-state")
	drill, err := backup.RunDrill(backup.DrillOptions{ArchivePath: archivePath, TargetDir: restoreDir, Deep: true})
	h.noErr(err, "restore drill")
	h.require(drill != nil && drill.Status == "success" && drill.FileCount > 0 &&
		drill.RestoredFiles == drill.FileCount && drill.StateInventoryOK && drill.SemanticChecked &&
		drill.RecordsChecked > 0 && len(drill.InvalidRecords) == 0 &&
		drill.DeepCheck != nil && drill.DeepCheck.Status == "passed" && drill.DeepCheck.Complete &&
		drill.DeepCheck.Summary.Violations == 0 && drill.DeepCheck.Summary.ChecksFailed == 0,
		"restore drill = %+v deep=%+v", drill, drill.DeepCheck)

	restored := propStartRestoredDaemon(t, restoreDir, "xfa2-restored")
	restored.runner = &reproRunner{processRunner: &processRunner{}, digest: wfImageDigest}
	h.setEndpoint(restored, restoreDir)

	h.at("restored-revisions")
	for ref, want := range headsBefore {
		repo, branch, _ := strings.Cut(ref, "@")
		h.require(h.branchHead(repo, branch) == want,
			"restored branch %s = %s, want %s", ref, h.branchHead(repo, branch), want)
	}
	for _, exp := range rawRevisions {
		h.expectFiles(exp.commit, exp.files)
		h.expectExternalRevision(exp.repo, exp.commit)
	}
	for _, exp := range revisions {
		h.expectRetainedRevision(exp)
	}
	restoredPromotion, err := h.c.InspectPromotion(promoted.ID)
	h.noErr(err, "inspect restored promotion")
	h.require(restoredPromotion.ID == promoted.ID && restoredPromotion.Status == promotion.StatusCompleted &&
		restoredPromotion.ResultRevision == second.validateOut &&
		restoredPromotion.Result.DeliveryKey == promoted.Result.DeliveryKey &&
		restoredPromotion.Provenance.Complete && len(restoredPromotion.Provenance.ProducerJobs) == 1,
		"restored promotion = %+v", restoredPromotion)
	restoredReject, err := h.c.InspectPromotion(rejectRecord.ID)
	h.noErr(err, "inspect restored rejected promotion")
	h.require(restoredReject.Status == promotion.StatusRejected && !restoredReject.Result.Applied &&
		!restoredReject.Result.BranchMoved && restoredReject.ResultRevision == rejected.OutputCommit,
		"restored rejected promotion = %+v", restoredReject)
	restoredBackfill, err := h.c.GetBackfill(finalBackfill.ID)
	h.noErr(err, "inspect restored backfill")
	h.require(restoredBackfill.ID == finalBackfill.ID && restoredBackfill.State == client.BackfillStateSucceeded &&
		len(restoredBackfill.Items) == 2 &&
		restoredBackfill.Items[0].JobID == finalBackfill.Items[0].JobID &&
		restoredBackfill.Items[1].JobID == finalBackfill.Items[1].JobID &&
		restoredBackfill.Items[0].OutputCommit == finalBackfill.Items[0].OutputCommit &&
		restoredBackfill.Items[1].OutputCommit == finalBackfill.Items[1].OutputCommit,
		"restored backfill = %+v, want unchanged items", restoredBackfill)

	// Restoring must not duplicate completed operations or their jobs/records.
	h.at("no-duplicate-restore")
	restoredJobs := workflowJobIDs(h.d.mustListJobs())
	h.require(reflect.DeepEqual(restoredJobs, originalJobs),
		"restored jobs differ from pre-backup jobs:\nrestored=%v\noriginal=%v", restoredJobs, originalJobs)
	restoredPromotions, err := h.c.ListPromotions("", "", 0)
	h.noErr(err, "list promotions after restore")
	restoredPromotionIDs := make([]string, 0, len(restoredPromotions.Promotions))
	for _, rec := range restoredPromotions.Promotions {
		restoredPromotionIDs = append(restoredPromotionIDs, rec.ID)
	}
	sort.Strings(restoredPromotionIDs)
	h.require(reflect.DeepEqual(restoredPromotionIDs, originalPromotionIDs),
		"restored promotions = %v, want %v", restoredPromotionIDs, originalPromotionIDs)

	// Same-key promotion retry on the restored daemon replays the stored
	// record without moving a branch, adding a delivery, or adding a job.
	deliveriesBeforeRetry := len(h.d.allCommitDeliveries())
	replayedPromotion, err := h.c.ApplyPromotion(promoteReq)
	h.noErr(err, "replayed promotion apply on restored daemon")
	h.require(replayedPromotion.Replayed && replayedPromotion.ID == promoted.ID &&
		replayedPromotion.Status == promotion.StatusCompleted &&
		replayedPromotion.ResultRevision == promoted.ResultRevision &&
		replayedPromotion.Result.DeliveryKey == promoted.Result.DeliveryKey,
		"replayed promotion = %+v, want replayed record %s", replayedPromotion, promoted.ID)
	h.require(h.branchHead("validate", "production") == second.validateOut,
		"promotion retry moved production head to %s", h.branchHead("validate", "production"))
	h.require(len(h.d.allCommitDeliveries()) == deliveriesBeforeRetry,
		"promotion retry created a duplicate delivery: %d -> %d", deliveriesBeforeRetry, len(h.d.allCommitDeliveries()))
	h.require(reflect.DeepEqual(workflowJobIDs(h.d.mustListJobs()), originalJobs),
		"promotion retry changed restored job set")
	afterRetryPromotions, err := h.c.ListPromotions("", "", 0)
	h.noErr(err, "list promotions after retry")
	h.require(len(afterRetryPromotions.Promotions) == len(originalPromotions.Promotions),
		"promotion retry created a duplicate record: %d -> %d", len(originalPromotions.Promotions), len(afterRetryPromotions.Promotions))

	// Replayed rejected promotion stays a refusal with no second record.
	_, err = h.c.ApplyPromotion(client.PromotionApplyRequest{
		Action:                  promotion.ActionPromote,
		Source:                  "release@" + rejected.OutputCommit,
		Destination:             "release@production",
		ExpectedDestinationHead: releaseSeed.ID,
		ExpectedSourceCommit:    rejected.OutputCommit,
		ExpectedPlanHash:        rejectPlan.PlanHash,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          rejectKey,
	})
	h.require(err != nil, "rejected promotion retry succeeded")
	var retryPromoErr *client.PromotionError
	h.require(errors.As(err, &retryPromoErr) && retryPromoErr.Code == "validation_failed" && retryPromoErr.Replayed,
		"rejected promotion retry error = %v, want replayed validation_failed", err)
	h.require(h.branchHead("release", "production") == releaseSeed.ID,
		"rejected promotion retry moved release@production to %s", h.branchHead("release", "production"))

	// Replaying the already-completed replay request deduplicates to the
	// restored job without creating another job or output commit.
	restoredReplay, err := h.c.ReplayJob(second.trainJob.ID, false)
	h.noErr(err, "replayed replay request on restored daemon")
	h.require(restoredReplay.Deduplicated && restoredReplay.JobID == replayed.ID &&
		restoredReplay.OutputCommit == replayed.OutputCommit &&
		restoredReplay.ReplayOf == second.trainJob.ID &&
		restoredReplay.Mode == client.ReplayModeFull,
		"restored replay dedup = %+v, want deduplicated %s", restoredReplay, replayed.ID)
	h.require(h.branchHead("train", replayRes.OutputBranch) == replayed.OutputCommit,
		"restored replay retry moved replay branch to %s", h.branchHead("train", replayRes.OutputBranch))
	h.require(reflect.DeepEqual(workflowJobIDs(h.d.mustListJobs()), originalJobs),
		"restored replay retry changed restored job set")

	// Attribution survives retention and restore for both job-level and
	// live-pipeline cumulative usage.
	h.at("restored-attribution")
	for _, id := range []string{second.validateJob.ID, replayed.ID, finalBackfill.Items[0].JobID} {
		job, err := h.c.InspectJob(id)
		h.noErr(err, "inspect restored job "+id)
		h.expectJobAttribution(job, 1)
	}
	for _, name := range []string{"ingest", "train", "validate"} {
		info, err := h.c.InspectPipeline(name)
		h.noErr(err, "inspect restored pipeline "+name)
		h.require(info.Usage != nil && info.Usage.SchemaVersion == client.UsageSchemaVersion &&
			info.Usage.Jobs == 2 && info.Usage.LastUsage != nil,
			"restored pipeline %s usage = %+v, want 2 live jobs", name, info.Usage)
	}
	restoredUsage, err := h.c.UsageReport(client.UsageQuery{})
	h.noErr(err, "restored usage report")
	h.require(restoredUsage.SchemaVersion == client.UsageReportSchemaVersion &&
		restoredUsage.MissingUsageCount == 0 &&
		restoredUsage.Totals.UsageJobs == restoredUsage.JobsCount &&
		restoredUsage.Totals.InputTransferredBytes == usageReport.Totals.InputTransferredBytes &&
		restoredUsage.Totals.IncrementalStorageBytes == usageReport.Totals.IncrementalStorageBytes,
		"restored usage report = totals=%+v, want %+v", restoredUsage.Totals, usageReport.Totals)
	restoredStorage, err := h.c.Storage()
	h.noErr(err, "restored storage report")
	assertBreakdownReconciles(t, "restored storage/byRepository", restoredStorage.Attribution.ByRepository, restoredStorage)
	assertBreakdownReconciles(t, "restored storage/byPipeline", restoredStorage.Attribution.ByPipeline, restoredStorage)
	h.waitQuiescent()
}

// qualityProtectedReportExists is a local readability check for the durable
// protected quality mirror path used by the test expectations.
func qualityProtectedReportExists(state, jobID string) bool {
	_, err := os.Stat(quality.ProtectedReportPath(state, jobID))
	return err == nil
}
