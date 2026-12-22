package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/promotion"
)

// Durable producer disposition promotion coverage (A5-A7), cross-referenced by
// the A10 C1/deletion coverage map in the archived planning record
// docs/audits/archive/planning/producer-disposition-implementation-plan-2026-12-21.md.
// Prior fourth-audit C1 assertions from
// promotion_eligibility_evidence_test.go are represented here as durable
// disposition matrix states (failed/partial/quality-rejected/abandoned-killed/
// unknown/missing/corrupt/schema/tamper/lifecycle/conflict/inconsistent), plus
// override, deletion/bypass, plan/apply parity, and manual/unmanaged controls.

type promotionDispositionFixture struct {
	d    *daemon
	h    http.Handler
	base string
}

type promotionDispositionSpec struct {
	jobID        string
	pipeline     string
	commitID     string
	completeness string
	state        string
	outcome      string
	pub          string
	lifecycle    string
	reasonCode   string
	blocking     []string
	quality      string
	partial      bool
	kind         string
	ownership    string
	source       string
	manual       bool
}

func newPromotionDispositionFixture(t *testing.T) promotionDispositionFixture {
	t.Helper()
	d := newExplainTestDaemon(t)
	d.name = "disposition-promotion-test"
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"base.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	return promotionDispositionFixture{d: d, h: promotionTestHandler(d), base: base.ID}
}

func (f promotionDispositionFixture) managedCommit(t *testing.T, jobID, pipeline, lifecycle string) string {
	t.Helper()
	cm, err := f.d.store.StartManagedCommit("data", "staging", "", jobID, pipeline)
	if err != nil {
		t.Fatalf("start managed commit: %v", err)
	}
	if err := f.d.store.OverwriteFile(cm.ID, "out.txt", []byte("output")); err != nil {
		t.Fatalf("write managed output: %v", err)
	}
	switch lifecycle {
	case "abandoned":
		if _, err := f.d.store.AbandonManagedCommit(cm.ID, "producer failed"); err != nil {
			t.Fatalf("abandon managed commit: %v", err)
		}
	case "retained":
		if _, err := f.d.store.RetainManagedCommit(cm.ID, "partial output retained"); err != nil {
			t.Fatalf("retain managed commit: %v", err)
		}
	default:
		if _, err := f.d.store.FinishCommit(cm.ID, "", false); err != nil {
			t.Fatalf("finish managed commit: %v", err)
		}
	}
	return cm.ID
}

func (f promotionDispositionFixture) writeJob(t *testing.T, jobID, pipeline, commitID, state string, partial bool) *jobRec {
	t.Helper()
	rec := promotionTestJobRec(jobID, pipeline, commitID, "manifest-"+jobID, nil)
	rec.State = state
	if state != stateSuccess {
		rec.Reason = "producer " + state
		if partial {
			rec.DatumIDs = []string{"datum-ok", "datum-fail"}
			rec.DatumStates = map[string]string{"datum-ok": stateSuccess, "datum-fail": stateFailure}
			rec.Processed = 1
			rec.Failed = 1
			if rec.Manifest != nil {
				rec.Manifest.State = stateFailure
			}
		} else {
			rec.DatumIDs = []string{"datum-fail"}
			rec.DatumStates = map[string]string{"datum-fail": stateFailure}
			rec.Failed = 1
			rec.OutputCommit = commitID
		}
	}
	return rec
}

func (f promotionDispositionFixture) writeJobRecord(t *testing.T, rec *jobRec) {
	t.Helper()
	promotionTestWriteJob(t, f.d, rec)
}

func (s promotionDispositionSpec) record() disposition.Record {
	kind := s.kind
	if kind == "" {
		kind = disposition.ProducerJob
	}
	ownership := s.ownership
	if ownership == "" {
		ownership = disposition.OwnershipManaged
	}
	quality := s.quality
	if quality == "" {
		if s.completeness == disposition.CompletenessComplete {
			quality = disposition.QualityAbsentPolicy
		} else {
			quality = disposition.QualityAbsentPolicy
		}
	}
	blocking := append([]string{}, s.blocking...)
	if blocking == nil {
		blocking = []string{}
	}
	datums := disposition.Datums{Total: 1, Processed: 1}
	if s.partial {
		datums = disposition.Datums{Total: 2, Processed: 1, Failed: 1, PartialOutput: true}
	}
	source := s.source
	if source == "" {
		source = disposition.SourceSettlement
	}
	producer := disposition.Producer{Kind: kind, Pipeline: s.pipeline, PipelineVersion: 2}
	if !s.manual {
		producer.JobID = s.jobID
	} else if s.jobID != "" {
		producer.JobID = s.jobID
	}
	return disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          "data",
		OutputCommit:  s.commitID,
		OutputBranch:  "staging",
		Ownership:     ownership,
		Producer:      producer,
		Execution: disposition.Execution{
			State:   s.state,
			Outcome: s.outcome,
			Datums:  datums,
		},
		Completeness:    s.completeness,
		Reason:          disposition.Reason{Code: s.reasonCode, Message: "test disposition"},
		BlockingReasons: blocking,
		Publication: disposition.Publication{
			Outcome:               s.pub,
			OutputCommitLifecycle: s.lifecycle,
		},
		Quality: disposition.Quality{
			EvidenceState: quality,
			FailedChecks:  []string{},
		},
		Inputs: disposition.Inputs{
			Bindings:     []disposition.Binding{},
			InputCommits: []string{},
		},
		Digests:    disposition.Digests{Scheme: disposition.DigestScheme},
		Timestamps: disposition.Timestamps{RecordedAt: "2026-12-16T12:00:00Z"},
		Source:     source,
	}
}

func (f promotionDispositionFixture) saveDisposition(t *testing.T, spec promotionDispositionSpec) *disposition.Record {
	t.Helper()
	rec := spec.record()
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		t.Fatalf("seal disposition: %v", err)
	}
	if _, err := f.d.saveProducerDisposition(&rec); err != nil {
		t.Fatalf("save disposition: %v", err)
	}
	return &rec
}

func (f promotionDispositionFixture) dispositionPath(t *testing.T, commitID, fileName string) string {
	t.Helper()
	dir := filepath.Join(f.d.dispositionsRoot(), commitID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, fileName)
}

func dispositionPlan(t *testing.T, h http.Handler, source, dest string) client.PromotionPlan {
	t.Helper()
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: source, Destination: dest})
	if code != http.StatusOK {
		t.Fatalf("plan status=%d body=%s", code, raw)
	}
	return promotionTestDecodePlan(t, raw)
}

func dispositionApplyRefused(t *testing.T, h http.Handler, source, dest, head, key string, wantCodes ...string) promotionErrorBody {
	t.Helper()
	code, raw := promotionTestPostApply(t, h, promotionApplyRequest(source, dest, head, key))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("apply status=%d body=%s, want 422 refusal", code, raw)
	}
	body := promotionTestDecodeErr(t, raw)
	for _, want := range wantCodes {
		if body.Code != want {
			t.Fatalf("apply error code=%q, want %q (%+v)", body.Code, want, body)
		}
	}
	return body
}

func dispositionFindProducerReason(pj client.PromotionProducerJob, want string) bool {
	return promotionTestContains(pj.BlockingReasons, want)
}

func TestPromotionManagedDispositionEligibilityMatrix(t *testing.T) {
	type tc struct {
		name          string
		commitLife    string
		jobState      string
		jobPresent    bool
		jobPartial    bool
		spec          promotionDispositionSpec
		write         string // "", "missing", "corrupt", "schema", "tamper", "conflict"
		wantApplyable bool
		wantBlocking  string
		wantReason    string
	}
	cases := []tc{
		{
			name: "complete-success-allowed", commitLife: "finished", jobState: stateSuccess, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
				pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
			},
			write: "valid", wantApplyable: true,
		},
		{
			name: "failed-blocked", commitLife: "abandoned", jobState: stateFailure, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessFailed, state: disposition.StateFailure, outcome: "failure",
				pub: disposition.PubSuppressed, lifecycle: disposition.LifecycleAbandoned, reasonCode: "producer_failed",
				blocking: []string{"not_published", "producer_failed"},
			},
			write: "valid", wantBlocking: "validation_failed", wantReason: "producer_failed",
		},
		{
			name: "quality-rejected-blocked", commitLife: "abandoned", jobState: stateFailure, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessFailed, state: disposition.StateFailure, outcome: "failure",
				pub: disposition.PubSuppressed, lifecycle: disposition.LifecycleAbandoned, reasonCode: "quality_rejected",
				blocking: []string{"not_published", "quality_rejected"}, quality: disposition.QualityFailed,
			},
			write: "valid", wantBlocking: "validation_failed", wantReason: "quality_rejected",
		},
		{
			name: "partial-blocked", commitLife: "retained", jobState: stateFailure, jobPresent: true, jobPartial: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessPartial, state: disposition.StateFailure, outcome: "partial_failure",
				pub: disposition.PubRetained, lifecycle: disposition.LifecycleRetained, reasonCode: "partial_output",
				blocking: []string{"partial_output", "producer_failed"}, partial: true,
			},
			write: "valid", wantBlocking: "validation_failed", wantReason: "partial_output",
		},
		{
			name: "abandoned-killed-blocked", commitLife: "abandoned", jobState: stateKilled, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessAbandoned, state: disposition.StateKilled, outcome: "cancelled",
				pub: disposition.PubSuppressed, lifecycle: disposition.LifecycleAbandoned, reasonCode: "producer_killed",
				blocking: []string{"not_published", "producer_killed"},
			},
			write: "valid", wantBlocking: "validation_failed", wantReason: "producer_killed",
		},
		{
			name: "unknown-blocked", commitLife: "finished", jobState: stateSuccess, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessUnknown, state: disposition.StateSuccess, outcome: "success",
				pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_record_deleted",
				blocking: []string{"producer_disposition_unknown"},
			},
			write: "valid", wantBlocking: "validation_unavailable", wantReason: "producer_disposition_unknown",
		},
		{
			name: "missing-disposition-job-present", commitLife: "finished", jobState: stateSuccess, jobPresent: true,
			write: "missing", wantBlocking: "validation_unavailable", wantReason: "producer_disposition_missing",
		},
		{
			name: "legacy-managed-missing-disposition-no-job", commitLife: "finished", jobState: stateSuccess, jobPresent: false,
			write: "missing", wantBlocking: "validation_unavailable", wantReason: "producer_disposition_missing",
		},
		{
			name: "corrupt-disposition", commitLife: "finished", jobState: stateSuccess, jobPresent: true,
			write: "corrupt", wantBlocking: "validation_unavailable", wantReason: "producer_disposition_unreadable",
		},
		{
			name: "schema-unsupported", commitLife: "finished", jobState: stateSuccess, jobPresent: true,
			write: "schema", wantBlocking: "validation_unavailable", wantReason: "producer_disposition_schema_unsupported",
		},
		{
			name: "tampered-hash-mismatch", commitLife: "finished", jobState: stateSuccess, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
				pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
			},
			write: "tamper", wantBlocking: "validation_unavailable", wantReason: "producer_disposition_mismatch",
		},
		{
			name: "lifecycle-mismatch", commitLife: "abandoned", jobState: stateSuccess, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
				pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
			},
			write: "valid", wantBlocking: "validation_unavailable", wantReason: "producer_disposition_mismatch",
		},
		{
			name: "conflicting-duplicate", commitLife: "finished", jobState: stateSuccess, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
				pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
			},
			write: "conflict", wantBlocking: "validation_unavailable", wantReason: "producer_disposition_conflict",
		},
		{
			name: "complete-but-inconsistent-unverified", commitLife: "finished", jobState: stateSuccess, jobPresent: true,
			spec: promotionDispositionSpec{
				completeness: disposition.CompletenessComplete, state: disposition.StateFailure, outcome: "failure",
				pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
			},
			write: "valid", wantBlocking: "validation_failed", wantReason: "producer_disposition_mismatch",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newPromotionDispositionFixture(t)
			jobID := "job-" + strings.ReplaceAll(c.name, "_", "-")
			commitID := f.managedCommit(t, jobID, "train", c.commitLife)
			var job *jobRec
			if c.jobPresent {
				job = f.writeJob(t, jobID, "train", commitID, c.jobState, c.jobPartial)
			}
			spec := c.spec
			spec.jobID = jobID
			spec.pipeline = "train"
			spec.commitID = commitID
			var disp *disposition.Record
			switch c.write {
			case "valid":
				disp = f.saveDisposition(t, spec)
			case "missing":
			case "corrupt":
				path := f.dispositionPath(t, commitID, "job-"+jobID+".json")
				if err := os.WriteFile(path, []byte("{not-json"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "schema":
				path := f.dispositionPath(t, commitID, "job-"+jobID+".json")
				body, _ := json.Marshal(map[string]any{
					"schemaVersion": 2, "format": disposition.Format, "repo": "data",
					"outputCommit": commitID, "outputCommitLifecycle": "finished",
					"producer": map[string]any{"kind": disposition.ProducerJob, "jobId": jobID},
				})
				if err := os.WriteFile(path, body, 0o644); err != nil {
					t.Fatal(err)
				}
			case "tamper":
				disp = f.saveDisposition(t, spec)
				path := f.dispositionPath(t, commitID, disp.FileName())
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				tampered := strings.Replace(string(raw), `"pipeline":"train"`, `"pipeline":"tampered"`, 1)
				if tampered == string(raw) {
					t.Fatalf("tamper replacement did not change disposition bytes: %s", raw)
				}
				if err := os.WriteFile(path, []byte(tampered), 0o644); err != nil {
					t.Fatal(err)
				}
			case "conflict":
				disp = f.saveDisposition(t, spec)
				conflict := spec
				conflict.kind = disposition.ProducerManualCommit
				conflict.ownership = disposition.OwnershipManaged
				conflict.manual = true
				f.saveDisposition(t, conflict)
			}
			if job != nil {
				if disp != nil {
					job.DispositionID = disp.ID
					job.DispositionHash = disp.RecordHash
				}
				f.writeJobRecord(t, job)
			}
			source := "data@" + commitID
			plan := dispositionPlan(t, f.h, source, "data@production")
			if plan.Applyable != c.wantApplyable {
				t.Fatalf("plan applyable=%t, want %t; validation=%+v blocking=%+v provenance=%+v",
					plan.Applyable, c.wantApplyable, plan.Validation, plan.Blocking, plan.Provenance)
			}
			if len(plan.Provenance.ProducerJobs) == 0 {
				t.Fatalf("managed promotion plan has no producer entries: %+v", plan.Provenance)
			}
			if !c.wantApplyable {
				if len(plan.Blocking) == 0 || plan.Blocking[0].Code != c.wantBlocking {
					t.Fatalf("blocking=%+v, want code %q", plan.Blocking, c.wantBlocking)
				}
				if len(plan.Blocking[0].Reasons) == 0 ||
					!promotionTestContains(plan.Blocking[0].CheckIDs, "producer:"+jobID) {
					t.Fatalf("blocking structure = %+v, want producer check and reasons", plan.Blocking)
				}
				foundReason := false
				foundEligible := false
				for _, pj := range plan.Provenance.ProducerJobs {
					if pj.Eligible {
						foundEligible = true
					}
					if dispositionFindProducerReason(pj, c.wantReason) {
						foundReason = true
					}
				}
				if foundEligible {
					t.Fatalf("blocked managed producer projected eligible: %+v", plan.Provenance.ProducerJobs)
				}
				if !foundReason {
					evidence := append([]string{}, plan.Blocking[0].Reasons...)
					for _, ch := range plan.Validation.Checks {
						evidence = append(evidence, ch.Reason)
					}
					for _, pj := range plan.Provenance.ProducerJobs {
						evidence = append(evidence, pj.BlockingReasons...)
					}
					t.Fatalf("plan evidence missing reason %q: %s", c.wantReason, strings.Join(evidence, " | "))
				}
				// Prior C1 producer check schema and evidence are preserved for
				// every blocked durable disposition state.
				wantStatus := promotion.OutcomeUnavailable
				if c.wantBlocking == "validation_failed" {
					wantStatus = promotion.OutcomeFailed
				}
				check := promotionTestFindCheck(t, plan.Validation.Checks, "producer:"+jobID)
				if check.Kind != "producer" || !check.Required || check.Status != wantStatus ||
					!strings.Contains(check.Reason, c.wantReason) || check.Evidence.JobID != jobID {
					t.Fatalf("producer validation check = %+v, want status %q reason %q", check, wantStatus, c.wantReason)
				}
				if c.write == "valid" && disp != nil &&
					(check.Evidence.DispositionID != disp.ID || check.Evidence.DispositionHash != disp.RecordHash) {
					t.Fatalf("producer check evidence lost disposition anchors: %+v", check.Evidence)
				}
				// Prior C1 JSON contract remains stable.
				planDoc := promotionTestReportMap(t, plan)
				provDoc, ok := planDoc["provenance"].(map[string]any)
				if !ok {
					t.Fatalf("plan JSON missing provenance: %v", planDoc)
				}
				jobsDoc, ok := provDoc["producerJobs"].([]any)
				if !ok || len(jobsDoc) == 0 {
					t.Fatalf("plan JSON missing producerJobs: %v", provDoc)
				}
				var producerDoc map[string]any
				for _, entry := range jobsDoc {
					m, _ := entry.(map[string]any)
					if m["jobId"] == jobID {
						producerDoc = m
						break
					}
				}
				if producerDoc == nil || producerDoc["eligible"] != false {
					t.Fatalf("plan JSON producer entry = %v, want blocked job %q", jobsDoc, jobID)
				}
				if _, ok := producerDoc["blockingReasons"].([]any); !ok {
					t.Fatalf("plan JSON producer missing blockingReasons: %v", producerDoc)
				}
				blockDoc := planDoc["blocking"].([]any)[0].(map[string]any)
				if _, ok := blockDoc["reasons"].([]any); !ok {
					t.Fatalf("plan JSON blocking missing reasons: %v", blockDoc)
				}
				body := dispositionApplyRefused(t, f.h, source, "data@production", f.base, "apply-"+c.name, c.wantBlocking)
				if len(body.Blocking) == 0 || body.Blocking[0].Code != c.wantBlocking ||
					len(body.Blocking[0].Reasons) == 0 ||
					!promotionTestContains(body.Blocking[0].CheckIDs, "producer:"+jobID) {
					t.Fatalf("apply error blocking = %+v, want producer check %q", body.Blocking, jobID)
				}
				if got := f.d.store.HeadCommit("data", "production"); got != f.base {
					t.Fatalf("refused apply moved destination head to %q, want %q", got, f.base)
				}
				if _, ok := f.d.loadCommitDelivery(publicationKey("data", "production", commitID)); ok {
					t.Fatal("refused managed disposition promotion created a delivery")
				}
			} else {
				if len(plan.Validation.Checks) != 0 && plan.Validation.Outcome == promotion.OutcomeFailed {
					t.Fatalf("allowed plan has failed validation checks: %+v", plan.Validation)
				}
				pj := plan.Provenance.ProducerJobs[0]
				if pj.DispositionID == "" || pj.DispositionHash == "" ||
					pj.DispositionCompleteness != disposition.CompletenessComplete ||
					pj.DispositionOwnership != disposition.OwnershipManaged ||
					!pj.ProducerRecordAvailable {
					t.Fatalf("allowed producer disposition fields = %+v", pj)
				}
				code, raw := promotionTestPostApply(t, f.h, promotionApplyRequest(source, "data@production", f.base, "apply-"+c.name))
				if code != http.StatusOK {
					t.Fatalf("allowed apply status=%d body=%s", code, raw)
				}
				if got := f.d.store.HeadCommit("data", "production"); got != commitID {
					t.Fatalf("applied destination head = %q, want %q", got, commitID)
				}
			}
		})
	}
}

func TestPromotionManagedDispositionOverrideAndPolicy(t *testing.T) {
	t.Run("require-blocks-override-allows-and-audits", func(t *testing.T) {
		f := newPromotionDispositionFixture(t)
		jobID := "job-override"
		commitID := f.managedCommit(t, jobID, "train", "abandoned")
		job := f.writeJob(t, jobID, "train", commitID, stateFailure, false)
		disp := f.saveDisposition(t, promotionDispositionSpec{
			jobID: jobID, pipeline: "train", commitID: commitID,
			completeness: disposition.CompletenessFailed, state: disposition.StateFailure, outcome: "failure",
			pub: disposition.PubSuppressed, lifecycle: disposition.LifecycleAbandoned, reasonCode: "producer_failed",
			blocking: []string{"not_published", "producer_failed"},
		})
		job.DispositionID, job.DispositionHash = disp.ID, disp.RecordHash
		f.writeJobRecord(t, job)
		source := "data@" + commitID

		plan := dispositionPlan(t, f.h, source, "data@production")
		if plan.Applyable || plan.Validation.Outcome != promotion.OutcomeFailed || plan.Validation.Override != nil {
			t.Fatalf("require plan = %+v", plan)
		}
		dispositionApplyRefused(t, f.h, source, "data@production", f.base, "override-require-key", "validation_failed")

		// Prior C1 audited override assertions: invalid actor/reason refused at
		// plan and apply before audit reservation or mutation.
		for _, overrideBody := range []any{
			map[string]any{"actor": "release-eng", "reason": "   "},
			map[string]any{"actor": "", "reason": "emergency recovery"},
		} {
			code, raw := promotionTestPostPlanRawJSON(t, f.h, map[string]any{
				"source": source, "destination": "data@production", "override": overrideBody,
			})
			if code != http.StatusBadRequest || promotionTestDecodeErr(t, raw).Code != "invalid_override" {
				t.Fatalf("invalid override plan status=%d body=%s", code, raw)
			}
		}
		code, raw := promotionTestPostApplyRawJSON(t, f.h, map[string]any{
			"source": source, "destination": "data@production",
			"expectedDestinationHead": f.base, "validationPolicy": promotion.PolicyRequire,
			"idempotencyKey": "override-invalid-key",
			"override":       map[string]any{"actor": "release-eng"},
		})
		if code != http.StatusBadRequest || promotionTestDecodeErr(t, raw).Code != "invalid_override" {
			t.Fatalf("invalid override apply status=%d body=%s", code, raw)
		}
		if _, ok, _ := f.d.loadPromotionRecord(promotion.PromotionID("override-invalid-key")); ok {
			t.Fatal("invalid override created an audit record")
		}

		override := &client.PromotionOverrideRequest{Actor: "release-eng", Reason: "audited recovery of failed producer output"}
		code, raw = promotionTestPostPlan(t, f.h, client.PromotionPlanRequest{
			Source: source, Destination: "data@production", Override: override,
		})
		if code != http.StatusOK {
			t.Fatalf("override plan status=%d body=%s", code, raw)
		}
		overridePlan := promotionTestDecodePlan(t, raw)
		if !overridePlan.Applyable || !overridePlan.Validation.Overridden ||
			len(overridePlan.Blocking) != 0 || overridePlan.Validation.Outcome != promotion.OutcomeFailed ||
			overridePlan.Validation.Override == nil || !overridePlan.Validation.Override.Applied ||
			overridePlan.Validation.Override.Actor != override.Actor ||
			overridePlan.Validation.Override.Reason != override.Reason ||
			!promotionTestContains(overridePlan.Validation.Override.OverriddenChecks, "producer:"+jobID) ||
			overridePlan.Provenance.ProducerJobs[0].Eligible ||
			!dispositionFindProducerReason(overridePlan.Provenance.ProducerJobs[0], "producer_failed") ||
			!promotionTestContainsSubstring(overridePlan.Warnings, "override applied") ||
			!promotionTestContainsSubstring(overridePlan.Warnings, override.Actor) {
			t.Fatalf("override plan = applyable=%t validation=%+v producer=%+v warnings=%v",
				overridePlan.Applyable, overridePlan.Validation, overridePlan.Provenance.ProducerJobs, overridePlan.Warnings)
		}
		code, raw = promotionTestPostApplyRawJSON(t, f.h, map[string]any{
			"source": source, "destination": "data@production",
			"expectedDestinationHead": f.base, "validationPolicy": promotion.PolicyRequire,
			"idempotencyKey": "override-audit-key", "expectedPlanHash": overridePlan.PlanHash,
			"override": map[string]any{"actor": override.Actor, "reason": override.Reason},
		})
		if code != http.StatusOK {
			t.Fatalf("override apply status=%d body=%s", code, raw)
		}
		rec := promotionTestDecodeRecord(t, raw)
		if rec.Status != promotion.StatusCompleted || !rec.Result.BranchMoved ||
			rec.Validation.Override == nil || !rec.Validation.Override.Applied ||
			rec.Validation.Override.Actor != override.Actor || rec.Validation.Override.Reason != override.Reason {
			t.Fatalf("override record = %+v", rec)
		}
		if got := f.d.store.HeadCommit("data", "production"); got != commitID {
			t.Fatalf("override apply head = %q, want %q", got, commitID)
		}
		audit, err := os.ReadFile(filepath.Join(f.d.state, "promotions", rec.ID+".json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{override.Actor, override.Reason, `"producer_failed"`, `"applied": true`} {
			if !strings.Contains(string(audit), want) {
				t.Fatalf("audit manifest missing %q:\n%s", want, audit)
			}
		}
		// Reusing the key with a different override is an idempotency conflict,
		// not a silent replay.
		code, raw = promotionTestPostApplyRawJSON(t, f.h, map[string]any{
			"source": source, "destination": "data@production",
			"expectedDestinationHead": f.base, "validationPolicy": promotion.PolicyRequire,
			"idempotencyKey": "override-audit-key",
			"override":       map[string]any{"actor": "other-actor", "reason": "different"},
		})
		if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "idempotency_conflict" {
			t.Fatalf("override replay conflict status=%d body=%s", code, raw)
		}
	})

	t.Run("advisory-overrides-but-retains-blocking-evidence", func(t *testing.T) {
		f := newPromotionDispositionFixture(t)
		jobID := "job-advisory"
		commitID := f.managedCommit(t, jobID, "train", "finished")
		code, raw := promotionTestPostPlan(t, f.h, client.PromotionPlanRequest{
			Source: "data@" + commitID, Destination: "data@production", ValidationPolicy: promotion.PolicyAdvisory,
		})
		if code != http.StatusOK {
			t.Fatalf("advisory plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		if !plan.Applyable || !plan.Validation.Overridden ||
			plan.Validation.Outcome != promotion.OutcomeUnavailable {
			t.Fatalf("advisory missing-disposition plan = applyable=%t validation=%+v", plan.Applyable, plan.Validation)
		}
		if len(plan.Provenance.ProducerJobs) == 0 || plan.Provenance.ProducerJobs[0].Eligible ||
			!dispositionFindProducerReason(plan.Provenance.ProducerJobs[0], "producer_disposition_missing") {
			t.Fatalf("advisory policy erased missing disposition evidence: %+v", plan.Provenance)
		}
		foundUnavailable := false
		for _, ch := range plan.Validation.Checks {
			if ch.Kind == "producer" && ch.Status == promotion.OutcomeUnavailable {
				foundUnavailable = true
			}
		}
		if !foundUnavailable {
			t.Fatalf("advisory plan has no unavailable producer check: %+v", plan.Validation.Checks)
		}
		advReq := promotionApplyRequest("data@"+commitID, "data@production", f.base, "advisory-apply-key")
		advReq.ValidationPolicy = promotion.PolicyAdvisory
		code, raw = promotionTestPostApply(t, f.h, advReq)
		if code != http.StatusOK {
			t.Fatalf("advisory apply status=%d body=%s", code, raw)
		}
		rec := promotionTestDecodeRecord(t, raw)
		if rec.Status != promotion.StatusCompleted || !rec.Validation.Overridden ||
			len(rec.Provenance.ProducerJobs) == 0 || rec.Provenance.ProducerJobs[0].Eligible {
			t.Fatalf("advisory record = %+v", rec)
		}
	})

	t.Run("environment-require-forbids-override", func(t *testing.T) {
		f := newPromotionDispositionFixture(t)
		jobID := "job-env-deny"
		commitID := f.managedCommit(t, jobID, "train", "abandoned")
		spec := promotionDispositionSpec{
			jobID: jobID, pipeline: "train", commitID: commitID,
			completeness: disposition.CompletenessFailed, state: disposition.StateFailure, outcome: "failure",
			pub: disposition.PubSuppressed, lifecycle: disposition.LifecycleAbandoned, reasonCode: "producer_failed",
			blocking: []string{"not_published", "producer_failed"},
		}
		disp := f.saveDisposition(t, spec)
		job := f.writeJob(t, jobID, "train", commitID, stateFailure, false)
		job.DispositionID, job.DispositionHash = disp.ID, disp.RecordHash
		f.writeJobRecord(t, job)
		ws := promotionPolicyWorkspace(client.WorkspacePromotionPolicy{ValidationPolicy: "require", AllowOverride: false})
		if _, err := f.d.putWorkspace(ws); err != nil {
			t.Fatalf("put workspace: %v", err)
		}
		body, _ := json.Marshal(map[string]any{
			"source": "data@" + commitID, "destination": "data@production",
			"override": map[string]any{"actor": "ops", "reason": "emergency override"},
		})
		code, raw := promotionTestPostPlanRaw(t, f.h, string(body))
		if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "promotion_override_not_allowed" {
			t.Fatalf("override denial = %d %s", code, raw)
		}
	})
}

func TestPromotionManagedDispositionDeletionDoesNotImproveEligibility(t *testing.T) {
	// A10 deletion/bypass coverage: the prior C1 deletion assertions (output
	// revision record/content, destination head, plan/apply refusal and
	// producer failed/partial evidence) are retained alongside durable
	// disposition identity and job-record-unavailable projection.
	f := newPromotionDispositionFixture(t)
	jobID := "job-delete-partial"
	commitID := f.managedCommit(t, jobID, "train", "retained")
	job := f.writeJob(t, jobID, "train", commitID, stateFailure, true)
	disp := f.saveDisposition(t, promotionDispositionSpec{
		jobID: jobID, pipeline: "train", commitID: commitID, partial: true,
		completeness: disposition.CompletenessPartial, state: disposition.StateFailure, outcome: "partial_failure",
		pub: disposition.PubRetained, lifecycle: disposition.LifecycleRetained, reasonCode: "partial_output",
		blocking: []string{"partial_output", "producer_failed"},
	})
	job.DispositionID, job.DispositionHash = disp.ID, disp.RecordHash
	f.writeJobRecord(t, job)
	source := "data@" + commitID
	dispPath := filepath.Join(f.d.dispositionsRoot(), commitID, disp.FileName())
	dispRawBefore, err := os.ReadFile(dispPath)
	if err != nil {
		t.Fatalf("read disposition before deletion: %v", err)
	}
	commitPath := f.d.store.CommitPath("data", commitID)
	commitRawBefore, err := os.ReadFile(commitPath)
	if err != nil {
		t.Fatalf("read output commit before deletion: %v", err)
	}
	contentBefore, err := f.d.store.GetFile(commitID, "out.txt")
	if err != nil || string(contentBefore) != "output" {
		t.Fatalf("output content before deletion = %q, err=%v", contentBefore, err)
	}
	headBefore := f.d.store.HeadCommit("data", "staging")

	before := dispositionPlan(t, f.h, source, "data@production")
	if before.Applyable || before.Validation.Outcome != promotion.OutcomeFailed ||
		len(before.Blocking) == 0 || before.Blocking[0].Code != "validation_failed" ||
		!promotionTestContains(before.Blocking[0].CheckIDs, "producer:"+jobID) {
		t.Fatalf("before-deletion plan = %+v", before)
	}
	if err := f.d.guardProducerDispositionBeforeDeletion(job); err != nil {
		t.Fatalf("guard disposition before deletion: %v", err)
	}
	if err := os.RemoveAll(f.d.jobDir(job.ID)); err != nil {
		t.Fatalf("remove job dir: %v", err)
	}
	f.d.removeJobIndex(job.ID)
	f.d.observeProvenanceJobDeleted(job)

	// Output revision bytes, contents, branch head, and disposition bytes are
	// unchanged by deletion.
	if got := f.d.store.HeadCommit("data", "staging"); got != headBefore {
		t.Fatalf("output branch head after deletion = %q, want %q", got, headBefore)
	}
	commitRawAfter, err := os.ReadFile(commitPath)
	if err != nil || !bytes.Equal(commitRawBefore, commitRawAfter) {
		t.Fatalf("output commit record changed across deletion: %v", err)
	}
	contentAfter, err := f.d.store.GetFile(commitID, "out.txt")
	if err != nil || string(contentAfter) != string(contentBefore) {
		t.Fatalf("output content after deletion = %q, err=%v, want %q", contentAfter, err, contentBefore)
	}
	dispRawAfter, err := os.ReadFile(dispPath)
	if err != nil || !bytes.Equal(dispRawBefore, dispRawAfter) {
		t.Fatalf("durable disposition changed across deletion: %v", err)
	}

	after := dispositionPlan(t, f.h, source, "data@production")
	if after.Applyable {
		t.Fatalf("deleting producer job improved eligibility: %+v", after)
	}
	if after.Validation.Outcome == promotion.OutcomePassed || after.Validation.Outcome == promotion.OutcomeSkipped {
		t.Fatalf("post-deletion validation outcome = %q, want refusal maybe; %+v", after.Validation.Outcome, after.Validation)
	}
	found := false
	for _, pj := range after.Provenance.ProducerJobs {
		if pj.JobID == jobID && pj.Eligible {
			t.Fatalf("deleted-job producer projected eligible: %+v", pj)
		}
		if dispositionFindProducerReason(pj, "producer_failed") || dispositionFindProducerReason(pj, "partial_output") {
			found = true
		}
		if pj.DispositionID != disp.ID || pj.DispositionHash != disp.RecordHash ||
			pj.DispositionCompleteness != disposition.CompletenessPartial ||
			pj.ProducerRecordAvailable {
			t.Fatalf("post-deletion disposition fields = %+v", pj)
		}
	}
	if !found {
		t.Fatalf("post-deletion producer evidence lost failure reasons: %+v", after.Provenance.ProducerJobs)
	}
	if len(after.Blocking) == 0 ||
		!promotionTestContains(after.Blocking[0].CheckIDs, "producer:"+jobID) ||
		len(after.Blocking[0].Reasons) == 0 {
		t.Fatalf("post-deletion blocking = %+v", after.Blocking)
	}
	postCheck := promotionTestFindCheck(t, after.Validation.Checks, "producer:"+jobID)
	if postCheck.Kind != "producer" || !postCheck.Required || postCheck.Status != promotion.OutcomeFailed ||
		!strings.Contains(postCheck.Reason, "producer_failed") ||
		!strings.Contains(postCheck.Reason, "partial_output") {
		t.Fatalf("post-deletion producer check = %+v", postCheck)
	}
	body := dispositionApplyRefused(t, f.h, source, "data@production", f.base, "delete-partial-apply", "validation_failed")
	if len(body.Blocking) == 0 || !promotionTestContains(body.Blocking[0].CheckIDs, "producer:"+jobID) {
		t.Fatalf("post-deletion apply blocking = %+v", body.Blocking)
	}
	if got := f.d.store.HeadCommit("data", "production"); got != f.base {
		t.Fatalf("post-deletion apply moved destination head to %q", got)
	}
	if _, ok := f.d.loadCommitDelivery(publicationKey("data", "production", commitID)); ok {
		t.Fatal("post-deletion refused promotion created a delivery")
	}

	// A complete disposition whose producing job is deleted must also fail
	// closed because the surviving job/manifest evidence is gone.
	f2 := newPromotionDispositionFixture(t)
	jobID2 := "job-delete-complete"
	commitID2 := f2.managedCommit(t, jobID2, "train", "finished")
	job2 := f2.writeJob(t, jobID2, "train", commitID2, stateSuccess, false)
	disp2 := f2.saveDisposition(t, promotionDispositionSpec{
		jobID: jobID2, pipeline: "train", commitID: commitID2,
		completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
		pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
	})
	job2.DispositionID, job2.DispositionHash = disp2.ID, disp2.RecordHash
	f2.writeJobRecord(t, job2)
	allowed := dispositionPlan(t, f2.h, "data@"+commitID2, "data@production")
	if !allowed.Applyable {
		t.Fatalf("pre-deletion complete managed plan should be applyable: %+v", allowed)
	}
	if err := os.RemoveAll(f2.d.jobDir(job2.ID)); err != nil {
		t.Fatalf("remove complete job dir: %v", err)
	}
	f2.d.removeJobIndex(job2.ID)
	f2.d.observeProvenanceJobDeleted(job2)
	blocked := dispositionPlan(t, f2.h, "data@"+commitID2, "data@production")
	if blocked.Applyable {
		t.Fatalf("complete disposition with deleted job became applyable: %+v", blocked)
	}
	pj2 := blocked.Provenance.ProducerJobs[0]
	if pj2.Eligible || pj2.ProducerRecordAvailable ||
		!dispositionFindProducerReason(pj2, "producer_record_deleted") ||
		!dispositionFindProducerReason(pj2, "manifest_missing") {
		t.Fatalf("post-deletion complete producer = %+v", pj2)
	}
}

func TestPromotionManagedDispositionPlanApplyParity(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	jobID := "job-parity"
	commitID := f.managedCommit(t, jobID, "train", "finished")
	job := f.writeJob(t, jobID, "train", commitID, stateSuccess, false)
	disp := f.saveDisposition(t, promotionDispositionSpec{
		jobID: jobID, pipeline: "train", commitID: commitID,
		completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
		pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
	})
	job.DispositionID, job.DispositionHash = disp.ID, disp.RecordHash
	f.writeJobRecord(t, job)
	source := "data@" + commitID

	plan := dispositionPlan(t, f.h, source, "data@production")
	if !plan.Applyable || plan.PlanHash == "" {
		t.Fatalf("initial plan = %+v", plan)
	}
	// Corrupt the disposition after review: apply must re-plan server-side and
	// refuse; a stale plan hash is rejected as a conflict.
	path := f.dispositionPath(t, commitID, disp.FileName())
	if err := os.WriteFile(path, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := promotionApplyRequest(source, "data@production", f.base, "parity-stale-key")
	req.ExpectedPlanHash = plan.PlanHash
	code, raw := promotionTestPostApply(t, f.h, req)
	if code != http.StatusConflict {
		t.Fatalf("stale plan apply status=%d body=%s, want 409", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "plan_stale" {
		t.Fatalf("stale plan error = %+v", body)
	}
	if got := f.d.store.HeadCommit("data", "production"); got != f.base {
		t.Fatalf("stale apply moved destination head to %q", got)
	}

	blockedPlan := dispositionPlan(t, f.h, source, "data@production")
	if blockedPlan.Applyable || len(blockedPlan.Blocking) == 0 ||
		blockedPlan.Blocking[0].Code != "validation_unavailable" {
		t.Fatalf("post-corruption plan = %+v", blockedPlan)
	}
	dispositionApplyRefused(t, f.h, source, "data@production", f.base, "parity-fresh-key", "validation_unavailable")
	if got := f.d.store.HeadCommit("data", "production"); got != f.base {
		t.Fatalf("fresh blocked apply moved destination head to %q", got)
	}
}

func TestPromotionManualRevisionRemainsPromotable(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	manual := promotionTestCommit(t, f.d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"manual.txt": "manual"}})
	source := "data@" + manual.ID
	plan := dispositionPlan(t, f.h, source, "data@production")
	if !plan.Applyable || len(plan.Provenance.ProducerJobs) != 0 ||
		plan.Validation.Outcome != promotion.OutcomeSkipped {
		t.Fatalf("manual commit plan = applyable=%t provenance=%+v validation=%+v",
			plan.Applyable, plan.Provenance, plan.Validation)
	}
	code, raw := promotionTestPostApply(t, f.h, promotionApplyRequest(source, "data@production", f.base, "manual-apply-key"))
	if code != http.StatusOK {
		t.Fatalf("manual apply status=%d body=%s", code, raw)
	}
	if got := f.d.store.HeadCommit("data", "production"); got != manual.ID {
		t.Fatalf("manual apply head = %q, want %q", got, manual.ID)
	}

	// Optional manual-ownership disposition is exposed read-only and does not
	// turn a manual revision into a managed producer validation requirement.
	f2 := newPromotionDispositionFixture(t)
	manual2 := promotionTestCommit(t, f2.d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"manual2.txt": "manual"}})
	rec := promotionDispositionSpec{
		commitID: manual2.ID, manual: true, kind: disposition.ProducerManualCommit,
		ownership: disposition.OwnershipManual, source: disposition.SourceManual,
		completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
		pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "manual_commit",
	}.record()
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		t.Fatalf("seal manual disposition: %v", err)
	}
	if _, err := f2.d.saveProducerDisposition(&rec); err != nil {
		t.Fatalf("save manual disposition: %v", err)
	}
	manualPlan := dispositionPlan(t, f2.h, "data@"+manual2.ID, "data@production")
	if !manualPlan.Applyable {
		t.Fatalf("manual disposition plan not applyable: %+v", manualPlan)
	}
	if len(manualPlan.Provenance.ProducerJobs) != 1 ||
		manualPlan.Provenance.ProducerJobs[0].DispositionOwnership != disposition.OwnershipManual {
		t.Fatalf("manual disposition producer summary = %+v", manualPlan.Provenance.ProducerJobs)
	}
	for _, ch := range manualPlan.Validation.Checks {
		if ch.Kind == "producer" || ch.Kind == "provenance" {
			t.Fatalf("manual disposition added managed validation check: %+v", ch)
		}
	}
}

func TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers(t *testing.T) {
	t.Run("job-anchor-mismatch-blocks", func(t *testing.T) {
		f := newPromotionDispositionFixture(t)
		jobID := "job-anchor"
		commitID := f.managedCommit(t, jobID, "train", "finished")
		job := f.writeJob(t, jobID, "train", commitID, stateSuccess, false)
		disp := f.saveDisposition(t, promotionDispositionSpec{
			jobID: jobID, pipeline: "train", commitID: commitID,
			completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
			pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
		})
		job.DispositionID = "pd-wrong"
		job.DispositionHash = disp.RecordHash
		f.writeJobRecord(t, job)
		source := "data@" + commitID
		plan := dispositionPlan(t, f.h, source, "data@production")
		if plan.Applyable || len(plan.Blocking) == 0 || plan.Blocking[0].Code != "validation_unavailable" {
			t.Fatalf("anchor mismatch plan = %+v", plan)
		}
		if plan.Provenance.Complete || !dispositionFindProducerReason(plan.Provenance.ProducerJobs[0], "producer_disposition_conflict") {
			t.Fatalf("anchor mismatch provenance = %+v", plan.Provenance)
		}
		dispositionApplyRefused(t, f.h, source, "data@production", f.base, "anchor-mismatch-key", "validation_unavailable")
	})

	t.Run("multiple-producers-all-required", func(t *testing.T) {
		f := newPromotionDispositionFixture(t)
		primary := "job-primary"
		secondary := "job-secondary"
		commitID := f.managedCommit(t, primary, "train", "finished")
		jobA := f.writeJob(t, primary, "train", commitID, stateSuccess, false)
		jobB := f.writeJob(t, secondary, "train", commitID, stateFailure, false)
		dispA := f.saveDisposition(t, promotionDispositionSpec{
			jobID: primary, pipeline: "train", commitID: commitID,
			completeness: disposition.CompletenessComplete, state: disposition.StateSuccess, outcome: "success",
			pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_complete",
		})
		dispB := f.saveDisposition(t, promotionDispositionSpec{
			jobID: secondary, pipeline: "train", commitID: commitID,
			completeness: disposition.CompletenessFailed, state: disposition.StateFailure, outcome: "failure",
			pub: disposition.PubPublished, lifecycle: disposition.LifecycleFinished, reasonCode: "producer_failed",
			blocking: []string{"producer_failed"},
		})
		jobA.DispositionID, jobA.DispositionHash = dispA.ID, dispA.RecordHash
		jobB.DispositionID, jobB.DispositionHash = dispB.ID, dispB.RecordHash
		f.writeJobRecord(t, jobA)
		f.writeJobRecord(t, jobB)
		source := "data@" + commitID
		plan := dispositionPlan(t, f.h, source, "data@production")
		if plan.Applyable || len(plan.Provenance.ProducerJobs) != 2 {
			t.Fatalf("multi-producer plan = applyable=%t provenance=%+v", plan.Applyable, plan.Provenance)
		}
		eligibleProducers := 0
		for _, pj := range plan.Provenance.ProducerJobs {
			if pj.Eligible {
				eligibleProducers++
				if pj.JobID != primary {
					t.Fatalf("unexpected eligible producer: %+v", pj)
				}
			}
		}
		if eligibleProducers != 1 {
			t.Fatalf("eligible producers = %d, want only primary; %+v", eligibleProducers, plan.Provenance.ProducerJobs)
		}
		dispositionApplyRefused(t, f.h, source, "data@production", f.base, "multi-producer-key", "validation_failed")
	})
}
