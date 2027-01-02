package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/quality"
	"sandman/internal/store"
)

func promotionTestPostApplyRaw(t *testing.T, h http.Handler, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/promotions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func promotionTestPostApply(t *testing.T, h http.Handler, req client.PromotionApplyRequest) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return promotionTestPostApplyRaw(t, h, string(b))
}

func promotionTestDecodeRecord(t *testing.T, raw []byte) client.PromotionRecord {
	t.Helper()
	var rec client.PromotionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("decode promotion record: %v\n%s", err, raw)
	}
	return rec
}

func promotionTestSubscriberPipeline(t *testing.T, d *daemon, name string) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      name,
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: "data", Glob: "*", Branch: "production"},
			// A missing context pack makes spawnJob persist the failed job
			// synchronously before any execution runner is needed.
			Requires: &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save subscriber pipeline %s: %v", name, err)
	}
}

// promotionApplyFixture builds a same-repo base/source pair with a producer
// job and passed quality evidence. qualityStatus "" omits the report.
func promotionApplyFixture(t *testing.T, qualityStatus string, subscriber bool) (*daemon, http.Handler, client.Commit, client.Commit) {
	t.Helper()
	d := newExplainTestDaemon(t)
	d.name = "promo-test"
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"a.txt": "base", "old.txt": "old",
	}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{
		Writes:  map[string]string{"a.txt": "new", "b.txt": "added"},
		Deletes: []string{"old.txt"},
	})
	job := promotionTestJobRec("job-train", "train", source.ID, "manifest-train", source.Provenance)
	promotionTestWriteJob(t, d, job)
	if qualityStatus != "" {
		if err := quality.SaveReport(d.jobDir(job.ID), quality.Report{
			SchemaVersion: quality.SchemaVersion,
			JobID:         job.ID,
			Pipeline:      job.Pipeline,
			OutputCommit:  source.ID,
			Passed:        qualityStatus == quality.StatusPassed,
			Checks: []quality.CheckResult{{
				Name: "requiredPaths", Type: quality.TypeBuiltin, Status: qualityStatus,
				Passed: qualityStatus == quality.StatusPassed, Reason: "quality check " + qualityStatus,
			}},
		}); err != nil {
			t.Fatalf("save quality report: %v", err)
		}
	}
	if subscriber {
		promotionTestSubscriberPipeline(t, d, "serve")
	}
	return d, promotionTestHandler(d), base, source
}

func promotionApplyRequest(source, destination, expectedHead, key string) client.PromotionApplyRequest {
	return client.PromotionApplyRequest{
		Action:                  promotion.ActionPromote,
		Source:                  source,
		Destination:             destination,
		ExpectedDestinationHead: expectedHead,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          key,
	}
}

func promotionTestJobsFor(d *daemon, pipeline string) []client.Job {
	out := []client.Job{}
	for _, j := range d.mustListJobs() {
		if j.Pipeline == pipeline {
			out = append(out, j)
		}
	}
	return out
}

func promotionTestReadJobRec(t *testing.T, d *daemon, id string) jobRec {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(d.jobDir(id), "job.json"))
	if err != nil {
		t.Fatalf("read job %s: %v", id, err)
	}
	var rec jobRec
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("decode job %s: %v", id, err)
	}
	return rec
}

func TestPromoteApplyCASAdvancesOnceAndAudits(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	key := "apply-happy-key"
	req := promotionApplyRequest("data@staging", "data@production", base.ID, key)
	code, raw := promotionTestPostApply(t, h, req)
	if code != http.StatusOK {
		t.Fatalf("apply status = %d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	wantID := promotion.PromotionID(key)
	if rec.SchemaVersion != promotion.SchemaVersion || rec.ID != wantID || rec.Action != promotion.ActionPromote ||
		rec.Status != promotion.StatusCompleted || rec.Replayed || rec.IdempotencyKey != key || rec.RequestHash == "" || rec.PlanHash == "" {
		t.Fatalf("record header = %+v", rec)
	}
	if rec.ExpectedDestinationHead != base.ID || rec.ResultRevision != source.ID || rec.RollbackRevision == nil || *rec.RollbackRevision != base.ID || rec.NoChanges {
		t.Fatalf("record revisions: expected=%s result=%s rollback=%v", rec.ExpectedDestinationHead, rec.ResultRevision, rec.RollbackRevision)
	}
	if rec.Destination.Ref != "data@production" || rec.Destination.Repo != "data" || rec.Destination.Branch != "production" ||
		rec.Destination.PriorHead != base.ID || rec.Destination.ResultingHead != source.ID {
		t.Fatalf("record destination = %+v", rec.Destination)
	}
	if !rec.Result.Applied || !rec.Result.BranchMoved || rec.Result.FromHead != base.ID || rec.Result.ToHead != source.ID ||
		!rec.Result.DownstreamTriggered || rec.Result.DeliveryAction != "create" || rec.Result.DeliveryKey != publicationKey("data", "production", source.ID) ||
		rec.Result.DeliveryStateAtCompletion == "" {
		t.Fatalf("record result = %+v", rec.Result)
	}
	if rec.Error != nil {
		t.Fatalf("successful record error = %+v", rec.Error)
	}
	if rec.Diff.TotalChanges != 3 || rec.Diff.Counts.Added != 1 || rec.Diff.Counts.Modified != 1 || rec.Diff.Counts.Deleted != 1 ||
		len(rec.Diff.Files) != 3 || rec.Diff.BaseRevision != base.ID || rec.Diff.HeadRevision != source.ID {
		t.Fatalf("record diff = %+v", rec.Diff)
	}
	if len(rec.Provenance.ProducerJobs) != 1 || rec.Provenance.ProducerJobs[0].OutputCommit != source.ID || !rec.Provenance.Complete {
		t.Fatalf("record provenance = %+v", rec.Provenance)
	}
	if rec.Validation.Outcome != promotion.OutcomePassed || rec.Validation.Policy != promotion.PolicyRequire || len(rec.Validation.Checks) != 1 {
		t.Fatalf("record validation = %+v", rec.Validation)
	}
	if len(rec.Downstream) != 1 || rec.Downstream[0].Pipeline != "serve" || !rec.Downstream[0].WillTrigger {
		t.Fatalf("record downstream = %+v", rec.Downstream)
	}
	if rec.Delivery.Key != publicationKey("data", "production", source.ID) || rec.Delivery.Action != "create" || !rec.Delivery.Notify || rec.Delivery.Existing {
		t.Fatalf("record delivery = %+v", rec.Delivery)
	}
	for _, ts := range []string{rec.CreatedAt, rec.AppliedAt, rec.CompletedAt} {
		if ts == "" {
			t.Fatalf("record missing audit timestamp: %+v", rec)
		}
		if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
			t.Fatalf("timestamp %q is not RFC3339Nano: %v", ts, err)
		}
	}
	// Branch moved exactly once and the delivery created one job with the
	// watched destination branch identity.
	if head, err := d.store.BranchHead("data", "production"); err != nil || head != source.ID {
		t.Fatalf("destination head = %q err=%v, want %s", head, err, source.ID)
	}
	deliveryKey := publicationKey("data", "production", source.ID)
	drec, ok := d.loadCommitDelivery(deliveryKey)
	if !ok || drec.State != deliveryDelivered || !drec.Notify || drec.Branch != "production" || drec.CommitID != source.ID {
		t.Fatalf("delivery record = %+v ok=%t", drec, ok)
	}
	jobs := promotionTestJobsFor(d, "serve")
	if len(jobs) != 1 {
		t.Fatalf("serve jobs = %d, want 1: %+v", len(jobs), jobs)
	}
	jr := promotionTestReadJobRec(t, d, jobs[0].ID)
	if jr.Delivery != deliveryKey {
		t.Fatalf("job delivery key = %q, want %q", jr.Delivery, deliveryKey)
	}
	foundBinding := false
	for _, b := range jr.InputBindings {
		if b.Repo == "data" && b.Branch == "production" && b.Commit == source.ID {
			foundBinding = true
		}
	}
	if !foundBinding {
		t.Fatalf("job bindings do not carry watched destination identity: %+v", jr.InputBindings)
	}

	// The audit manifest is durable under <state>/promotions and embeds the
	// reviewed plan snapshots.
	auditPath := filepath.Join(d.state, "promotions", wantID+".json")
	fileBefore, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit manifest: %v", err)
	}
	if bytes.Contains(fileBefore, []byte(`"replayed"`)) {
		t.Fatalf("replayed must not be persisted in the audit manifest:\n%s", fileBefore)
	}
	var diskRec client.PromotionRecord
	if err := json.Unmarshal(fileBefore, &diskRec); err != nil {
		t.Fatalf("decode audit manifest: %v", err)
	}
	if diskRec.ID != wantID || diskRec.Status != promotion.StatusCompleted || diskRec.Diff.TotalChanges != 3 ||
		diskRec.Provenance.SourceCommit != source.ID || len(diskRec.Validation.Checks) != 1 ||
		diskRec.Result.DeliveryKey != deliveryKey || diskRec.CreatedAt == "" {
		t.Fatalf("disk audit manifest = %+v", diskRec)
	}

	// Same key + same request: identical terminal record with replayed:true,
	// no ref move, no second delivery/job, and no audit rewrite.
	code, raw = promotionTestPostApply(t, h, req)
	if code != http.StatusOK {
		t.Fatalf("replay status = %d body=%s", code, raw)
	}
	replayed := promotionTestDecodeRecord(t, raw)
	if !replayed.Replayed || replayed.ID != rec.ID || replayed.Status != rec.Status ||
		replayed.Result.ToHead != rec.Result.ToHead || replayed.Result.DeliveryKey != rec.Result.DeliveryKey {
		t.Fatalf("replayed record = %+v (original %+v)", replayed, rec)
	}
	if got, _ := d.store.BranchHead("data", "production"); got != source.ID {
		t.Fatalf("head after replay = %q, want %s", got, source.ID)
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != 1 {
		t.Fatalf("jobs after replay = %d, want 1", len(jobs))
	}
	if drec, ok := d.loadCommitDelivery(deliveryKey); !ok || drec.State != deliveryDelivered {
		t.Fatalf("delivery after replay = %+v ok=%t", drec, ok)
	}
	fileAfter, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit manifest after replay: %v", err)
	}
	if !bytes.Equal(fileBefore, fileAfter) {
		t.Fatalf("terminal audit manifest was rewritten by a replay")
	}
}

func TestRetargetBranchExpectedStructuredConflictAndInterleave(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"a.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"a.txt": "source"}})

	// Expected-head mismatch: structured conflict and no ref change.
	if _, err := d.store.RetargetBranchExpected("data", "production", source.ID, "ffffffffffffffff"); err == nil {
		t.Fatal("mismatched expected head succeeded")
	} else {
		var conflict *store.BranchHeadConflictError
		if !errors.As(err, &conflict) || conflict.Expected != "ffffffffffffffff" || conflict.Current != base.ID ||
			conflict.Repo != "data" || conflict.Branch != "production" {
			t.Fatalf("conflict error = %#v (%v)", conflict, err)
		}
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("conflict changed head to %q", head)
	}
	if _, err := d.store.RetargetBranchExpected("data", "production", source.ID, base.ID); err != nil {
		t.Fatalf("matching expected head failed: %v", err)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("head = %q, want %s", head, source.ID)
	}

	// CAS interleaved with commit finalization under the same store lock:
	// exactly one writer observes success, the other a structured refusal.
	for trial := range 8 {
		d2 := newExplainTestDaemon(t)
		base2 := promotionTestCommit(t, d2, "data", "master", promotionCommitOpts{Writes: map[string]string{"a.txt": "base"}})
		branch := "prod-" + string(rune('a'+trial))
		promotionTestBranch(t, d2, "data", branch, base2.ID)
		promotionTestBranch(t, d2, "data", "staging", base2.ID)
		source2 := promotionTestCommit(t, d2, "data", "staging", promotionCommitOpts{Writes: map[string]string{"a.txt": "source"}})
		open, err := d2.store.StartCommit("data", branch, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := d2.store.PutFile(open.ID, "b.txt", []byte("open")); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		casErr := make(chan error, 1)
		finErr := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, err := d2.store.RetargetBranchExpected("data", branch, source2.ID, base2.ID)
			casErr <- err
		}()
		go func() {
			defer wg.Done()
			<-start
			_, err := d2.store.FinishCommit(open.ID, "", false)
			finErr <- err
		}()
		close(start)
		wg.Wait()
		cas, fin := <-casErr, <-finErr
		successes := 0
		if cas == nil {
			successes++
		} else {
			var conflict *store.BranchHeadConflictError
			if !errors.As(cas, &conflict) {
				t.Fatalf("trial %d CAS error = %T %v", trial, cas, cas)
			}
		}
		if fin == nil {
			successes++
		} else if !errors.Is(fin, store.ErrStaleHead) {
			t.Fatalf("trial %d finish error = %v, want ErrStaleHead", trial, fin)
		}
		if successes != 1 {
			t.Fatalf("trial %d successes = %d, want exactly one (cas=%v fin=%v)", trial, successes, cas, fin)
		}
		head, _ := d2.store.BranchHead("data", branch)
		if cas == nil && head != source2.ID {
			t.Fatalf("trial %d CAS won but head = %q, want %s", trial, head, source2.ID)
		}
		if fin == nil && head != open.ID {
			t.Fatalf("trial %d finish won but head = %q, want %s", trial, head, open.ID)
		}
	}
}

func TestPromoteApplyTwoKeysRaceOneWins(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	type outcome struct {
		code int
		raw  []byte
	}
	outcomes := make([]outcome, 2)
	var wg sync.WaitGroup
	keys := []string{"race-key-one", "race-key-two"}
	for i := range keys {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, raw := promotionTestPostApply(t, h, promotionApplyRequest("data@staging", "data@production", base.ID, keys[i]))
			outcomes[i] = outcome{code: code, raw: raw}
		}(i)
	}
	wg.Wait()
	winners, losers := 0, 0
	for i, out := range outcomes {
		switch out.code {
		case http.StatusOK:
			winners++
			rec := promotionTestDecodeRecord(t, out.raw)
			if rec.Status != promotion.StatusCompleted || rec.Replayed || rec.ID != promotion.PromotionID(keys[i]) {
				t.Fatalf("winner record = %+v", rec)
			}
		case http.StatusConflict:
			losers++
			body := promotionTestDecodeErr(t, out.raw)
			if body.Code != "destination_head_changed" || body.ExpectedDestinationHead != base.ID || body.CurrentDestinationHead != source.ID {
				t.Fatalf("loser error = %+v", body)
			}
		default:
			t.Fatalf("race outcome %d = %d body=%s", i, out.code, out.raw)
		}
	}
	if winners != 1 || losers != 1 {
		t.Fatalf("race winners=%d losers=%d, want 1/1", winners, losers)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("head after race = %q, want %s", head, source.ID)
	}
	deliveries := 0
	for _, rec := range d.allCommitDeliveries() {
		if rec.CommitID == source.ID && rec.Branch == "production" {
			deliveries++
		}
	}
	if deliveries != 1 {
		t.Fatalf("delivery records for source = %d, want 1", deliveries)
	}
}

func TestPromoteApplyStaleHeadAndValidationGate(t *testing.T) {
	// Stale expected destination head: 409 conflict, no mutation, terminal
	// conflict record replayed by key.
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	stale := "eeeeeeeeeeeeeeee"
	key := "stale-head-key"
	req := promotionApplyRequest("data@staging", "data@production", stale, key)
	code, raw := promotionTestPostApply(t, h, req)
	if code != http.StatusConflict {
		t.Fatalf("stale status = %d body=%s", code, raw)
	}
	body := promotionTestDecodeErr(t, raw)
	if body.Code != "destination_head_changed" || body.ExpectedDestinationHead != stale || body.CurrentDestinationHead != base.ID ||
		body.PromotionID != promotion.PromotionID(key) || body.IdempotencyKey != key || body.Replayed {
		t.Fatalf("stale error = %+v", body)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("stale head moved to %q", head)
	}
	if _, ok := d.loadCommitDelivery(publicationKey("data", "production", source.ID)); ok {
		t.Fatal("stale apply created a delivery")
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != 0 {
		t.Fatalf("stale apply created subscriber jobs: %+v", jobs)
	}
	conflictRec, ok, err := promotion.Load(d.state, promotion.PromotionID(key))
	if err != nil || !ok {
		t.Fatalf("conflict record not persisted: ok=%t err=%v", ok, err)
	}
	if conflictRec.Status != promotion.StatusConflict || conflictRec.Error == nil ||
		conflictRec.Error.Code != "destination_head_changed" || conflictRec.Error.ExpectedDestinationHead != stale ||
		conflictRec.Error.CurrentDestinationHead != base.ID || conflictRec.Result.Applied || conflictRec.Result.BranchMoved {
		t.Fatalf("conflict record = %+v", conflictRec)
	}
	auditPath := filepath.Join(d.state, "promotions", promotion.PromotionID(key)+".json")
	before, _ := os.ReadFile(auditPath)
	code, raw = promotionTestPostApply(t, h, req)
	if code != http.StatusConflict {
		t.Fatalf("stale replay status = %d body=%s", code, raw)
	}
	body = promotionTestDecodeErr(t, raw)
	if body.Code != "destination_head_changed" || !body.Replayed || body.ExpectedDestinationHead != stale ||
		body.CurrentDestinationHead != base.ID || body.PromotionID != promotion.PromotionID(key) {
		t.Fatalf("stale replay error = %+v", body)
	}
	after, _ := os.ReadFile(auditPath)
	if !bytes.Equal(before, after) {
		t.Fatal("stale conflict replays rewrote the terminal audit record")
	}

	// Failed validation under require: 422 validation_failed, no ref move,
	// rejected audit record with blocking evidence, replayed refusal.
	d2, h2, base2, _ := promotionApplyFixture(t, quality.StatusFailed, false)
	key2 := "validation-failed-key"
	req2 := promotionApplyRequest("data@staging", "data@production", base2.ID, key2)
	code, raw = promotionTestPostApply(t, h2, req2)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("validation status = %d body=%s", code, raw)
	}
	body = promotionTestDecodeErr(t, raw)
	if body.Code != "validation_failed" || len(body.Blocking) == 0 || body.Blocking[0].Code != "validation_failed" ||
		len(body.Blocking[0].CheckIDs) == 0 || body.PromotionID != promotion.PromotionID(key2) || body.Replayed {
		t.Fatalf("validation error = %+v", body)
	}
	if head, _ := d2.store.BranchHead("data", "production"); head != base2.ID {
		t.Fatalf("validation refusal moved head to %q", head)
	}
	rejected, ok, err := promotion.Load(d2.state, promotion.PromotionID(key2))
	if err != nil || !ok || rejected.Status != promotion.StatusRejected || rejected.Error == nil ||
		rejected.Error.Code != "validation_failed" || rejected.Validation.Outcome != promotion.OutcomeFailed ||
		len(rejected.Validation.Checks) != 1 || rejected.Validation.Checks[0].Status != promotion.OutcomeFailed {
		t.Fatalf("rejected record = %+v ok=%t err=%v", rejected, ok, err)
	}
	code, raw = promotionTestPostApply(t, h2, req2)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("validation replay status = %d body=%s", code, raw)
	}
	body = promotionTestDecodeErr(t, raw)
	if body.Code != "validation_failed" || !body.Replayed || len(body.Blocking) == 0 {
		t.Fatalf("validation replay error = %+v", body)
	}

	// Unavailable provenance evidence (producer manifest missing) under
	// require: 422 validation_unavailable.
	d3 := newExplainTestDaemon(t)
	base3 := promotionTestCommit(t, d3, "data", "master", promotionCommitOpts{Writes: map[string]string{"a.txt": "base"}})
	promotionTestBranch(t, d3, "data", "production", base3.ID)
	promotionTestBranch(t, d3, "data", "staging", base3.ID)
	source3 := promotionTestCommit(t, d3, "data", "staging", promotionCommitOpts{Writes: map[string]string{"a.txt": "new"}})
	job3 := promotionTestJobRec("job-no-manifest", "train", source3.ID, "manifest-x", nil)
	job3.Manifest = nil
	promotionTestWriteJob(t, d3, job3)
	h3 := promotionTestHandler(d3)
	code, raw = promotionTestPostApply(t, h3, promotionApplyRequest("data@staging", "data@production", base3.ID, "validation-unavailable-key"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("unavailable status = %d body=%s", code, raw)
	}
	body = promotionTestDecodeErr(t, raw)
	if body.Code != "validation_unavailable" || len(body.Blocking) == 0 {
		t.Fatalf("unavailable error = %+v", body)
	}
	if head, _ := d3.store.BranchHead("data", "production"); head != base3.ID {
		t.Fatalf("unavailable refusal moved head to %q", head)
	}

	// Advisory policy applies, records overridden:true and failed evidence.
	d4, h4, base4, source4 := promotionApplyFixture(t, quality.StatusFailed, false)
	req4 := promotionApplyRequest("data@staging", "data@production", base4.ID, "validation-advisory-key")
	req4.ValidationPolicy = promotion.PolicyAdvisory
	code, raw = promotionTestPostApply(t, h4, req4)
	if code != http.StatusOK {
		t.Fatalf("advisory status = %d body=%s", code, raw)
	}
	rec4 := promotionTestDecodeRecord(t, raw)
	if rec4.Status != promotion.StatusCompleted || !rec4.Validation.Overridden || rec4.Validation.Outcome != promotion.OutcomeFailed ||
		headOrDefault(d4, "data", "production") != source4.ID {
		t.Fatalf("advisory record = %+v", rec4)
	}

	// No checks apply (external commit, no producer job): skipped applies.
	d5 := newExplainTestDaemon(t)
	base5 := promotionTestCommit(t, d5, "data", "master", promotionCommitOpts{Writes: map[string]string{"a.txt": "base"}})
	promotionTestBranch(t, d5, "data", "production", base5.ID)
	promotionTestBranch(t, d5, "data", "staging", base5.ID)
	source5 := promotionTestCommit(t, d5, "data", "staging", promotionCommitOpts{Writes: map[string]string{"a.txt": "new"}})
	h5 := promotionTestHandler(d5)
	code, raw = promotionTestPostApply(t, h5, promotionApplyRequest("data@staging", "data@production", base5.ID, "validation-skipped-key"))
	if code != http.StatusOK {
		t.Fatalf("skipped status = %d body=%s", code, raw)
	}
	rec5 := promotionTestDecodeRecord(t, raw)
	if rec5.Status != promotion.StatusCompleted || rec5.Validation.Outcome != promotion.OutcomeSkipped ||
		headOrDefault(d5, "data", "production") != source5.ID {
		t.Fatalf("skipped record = %+v", rec5)
	}

	// Expected plan hash pin: validation evidence changes after review →
	// plan_stale 409 with no mutation.
	d6, h6, base6, source6 := promotionApplyFixture(t, quality.StatusPassed, false)
	code, planRaw := promotionTestPostPlan(t, h6, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", code, planRaw)
	}
	plan := promotionTestDecodePlan(t, planRaw)
	// Flip the recorded quality evidence so the recomputed plan hash changes.
	job6Dir := d6.jobDir("job-train")
	if err := quality.SaveReport(job6Dir, quality.Report{
		SchemaVersion: quality.SchemaVersion, JobID: "job-train", Pipeline: "train",
		OutputCommit: source6.ID, Passed: false,
		Checks: []quality.CheckResult{{Name: "requiredPaths", Type: quality.TypeBuiltin, Status: quality.StatusFailed, Passed: false, Reason: "changed"}},
	}); err != nil {
		t.Fatal(err)
	}
	req6 := promotionApplyRequest("data@staging", "data@production", base6.ID, "plan-stale-key")
	req6.ExpectedPlanHash = plan.PlanHash
	code, raw = promotionTestPostApply(t, h6, req6)
	if code != http.StatusConflict {
		t.Fatalf("plan pin status = %d body=%s", code, raw)
	}
	body = promotionTestDecodeErr(t, raw)
	if body.Code != "plan_stale" || body.PromotionID != promotion.PromotionID("plan-stale-key") {
		t.Fatalf("plan pin error = %+v", body)
	}
	if head, _ := d6.store.BranchHead("data", "production"); head != base6.ID {
		t.Fatalf("plan stale moved head to %q", head)
	}
	staleRec, _, _ := promotion.Load(d6.state, promotion.PromotionID("plan-stale-key"))
	if staleRec.Status != promotion.StatusConflict || staleRec.Error == nil || staleRec.Error.Code != "plan_stale" {
		t.Fatalf("plan stale record = %+v", staleRec)
	}
}

func headOrDefault(d *daemon, repo, branch string) string {
	if h, err := d.store.BranchHead(repo, branch); err == nil {
		return h
	}
	return ""
}

func TestPromoteApplyPinsNoOpAndIdempotency(t *testing.T) {
	// Expected source commit pin mismatch.
	d, h, base, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	req := promotionApplyRequest("data@staging", "data@production", base.ID, "source-pin-key")
	req.ExpectedSourceCommit = base.ID
	code, raw := promotionTestPostApply(t, h, req)
	if code != http.StatusConflict {
		t.Fatalf("source pin status = %d body=%s", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "source_revision_changed" {
		t.Fatalf("source pin error = %+v", body)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("source pin mismatch moved head")
	}

	// Source branch moved without a pin resolves the current head.
	d2, h2, base2, source2a := promotionApplyFixture(t, quality.StatusPassed, false)
	source2b := promotionTestCommit(t, d2, "data", "staging", promotionCommitOpts{Writes: map[string]string{"moved.txt": "later"}})
	code, raw = promotionTestPostApply(t, h2, promotionApplyRequest("data@staging", "data@production", base2.ID, "no-pin-key"))
	if code != http.StatusOK {
		t.Fatalf("unpinned status = %d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	if rec.ResultRevision != source2b.ID || rec.Source.Commit != source2b.ID {
		t.Fatalf("unpinned promote did not resolve current source head: result=%s source=%s", rec.ResultRevision, rec.Source.Commit)
	}
	_ = source2a

	// Explicit commit source stays pinned even when the branch moved.
	d3, h3, base3, source3 := promotionApplyFixture(t, quality.StatusPassed, false)
	promotionTestCommit(t, d3, "data", "staging", promotionCommitOpts{Writes: map[string]string{"moved.txt": "later"}})
	code, raw = promotionTestPostApply(t, h3, promotionApplyRequest("data@"+source3.ID, "data@production", base3.ID, "commit-pin-key"))
	if code != http.StatusOK {
		t.Fatalf("commit ref status = %d body=%s", code, raw)
	}
	if rec := promotionTestDecodeRecord(t, raw); rec.ResultRevision != source3.ID {
		t.Fatalf("commit ref moved to %s, want pinned %s", rec.ResultRevision, source3.ID)
	}

	// No-op: source already equals destination head; expected head still
	// checked, no ref write, no delivery, no jobs, rollbackRevision null.
	d4, h4, base4, source4 := promotionApplyFixture(t, quality.StatusPassed, false)
	promotionTestBranch(t, d4, "data", "production", source4.ID)
	code, raw = promotionTestPostApply(t, h4, promotionApplyRequest("data@staging", "data@production", source4.ID, "noop-key"))
	if code != http.StatusOK {
		t.Fatalf("no-op status = %d body=%s", code, raw)
	}
	noop := promotionTestDecodeRecord(t, raw)
	if noop.Status != promotion.StatusNoop || !noop.NoChanges || noop.RollbackRevision != nil ||
		noop.Result.Applied || noop.Result.BranchMoved || noop.Result.DownstreamTriggered ||
		noop.Delivery.Action != "none" {
		t.Fatalf("no-op record = %+v", noop)
	}
	if noop.Delivery.Action != "none" || noop.Delivery.Notify || noop.Result.DeliveryAction != "" || noop.Result.DeliveryKey != "" {
		t.Fatalf("no-op delivery fields = %+v result=%+v", noop.Delivery, noop.Result)
	}
	if head, _ := d4.store.BranchHead("data", "production"); head != source4.ID {
		t.Fatalf("no-op moved head to %q", head)
	}
	if _, ok := d4.loadCommitDelivery(publicationKey("data", "production", source4.ID)); ok {
		t.Fatal("no-op created a delivery record")
	}
	if jobs := promotionTestJobsFor(d4, "serve"); len(jobs) != 0 {
		t.Fatalf("no-op created subscriber jobs: %+v", jobs)
	}
	if rec, ok, _ := promotion.Load(d4.state, promotion.PromotionID("noop-key")); !ok || rec.Status != promotion.StatusNoop {
		t.Fatalf("no-op audit record = %+v ok=%t", rec, ok)
	}
	// No-op with a stale expected head is refused.
	code, raw = promotionTestPostApply(t, h4, promotionApplyRequest("data@staging", "data@production", base4.ID, "noop-stale-key"))
	if code != http.StatusConflict {
		t.Fatalf("no-op stale status = %d body=%s", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "destination_head_changed" {
		t.Fatalf("no-op stale error = %+v", body)
	}

	// Open commit on the destination stays open and its later finish hits
	// the existing StaleHeadError after promotion advances the head.
	d5, h5, base5, source5 := promotionApplyFixture(t, quality.StatusPassed, false)
	open := promotionTestCommitOpen(t, d5, "data", "production")
	code, raw = promotionTestPostApply(t, h5, promotionApplyRequest("data@staging", "data@production", base5.ID, "open-commit-key"))
	if code != http.StatusOK {
		t.Fatalf("open-commit promotion status = %d body=%s", code, raw)
	}
	if head, _ := d5.store.BranchHead("data", "production"); head != source5.ID {
		t.Fatalf("head = %q, want %s", head, source5.ID)
	}
	if _, err := d5.store.FinishCommit(open.ID, "", false); err == nil || !errors.Is(err, store.ErrStaleHead) {
		t.Fatalf("finishing open commit after promotion err=%v, want ErrStaleHead", err)
	}
	var she *store.StaleHeadError
	if err := func() error { _, e := d5.store.FinishCommit(open.ID, "", false); return e }(); !errors.As(err, &she) || she.Expected != base5.ID || she.Actual != source5.ID {
		t.Fatalf("stale head error = %v", err)
	}

	// Same key + different request hash: 409 idempotency_conflict without
	// mutation; a different key targeting the old head conflicts.
	d6, h6, base6, source6 := promotionApplyFixture(t, quality.StatusPassed, false)
	key6 := "reuse-key"
	req6 := promotionApplyRequest("data@staging", "data@production", base6.ID, key6)
	if code, raw := promotionTestPostApply(t, h6, req6); code != http.StatusOK {
		t.Fatalf("initial apply status=%d body=%s", code, raw)
	}
	diffReq := req6
	diffReq.AllowEmpty = true
	code, raw = promotionTestPostApply(t, h6, diffReq)
	if code != http.StatusConflict {
		t.Fatalf("idempotency conflict status=%d body=%s", code, raw)
	}
	body := promotionTestDecodeErr(t, raw)
	if body.Code != "idempotency_conflict" || body.PromotionID != promotion.PromotionID(key6) || body.IdempotencyKey != key6 {
		t.Fatalf("idempotency conflict error = %+v", body)
	}
	if rec, _, _ := promotion.Load(d6.state, promotion.PromotionID(key6)); rec.Status != promotion.StatusCompleted || rec.ResultRevision != source6.ID {
		t.Fatalf("idempotency conflict mutated record: %+v", rec)
	}
	code, raw = promotionTestPostApply(t, h6, promotionApplyRequest("data@staging", "data@production", base6.ID, "new-key-after-complete"))
	if code != http.StatusConflict {
		t.Fatalf("old expected head status=%d body=%s", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "destination_head_changed" ||
		body.ExpectedDestinationHead != base6.ID || body.CurrentDestinationHead != source6.ID {
		t.Fatalf("old expected head error = %+v", body)
	}

	// Invalid idempotency keys are 400 invalid_idempotency_key.
	badKeys := []string{"", strings.Repeat("a", 257), "bad\nkey", " leading", "trailing "}
	for _, key := range badKeys {
		req := promotionApplyRequest("data@staging", "data@production", base6.ID, key)
		code, raw := promotionTestPostApply(t, h6, req)
		if code != http.StatusBadRequest {
			t.Fatalf("bad key %q status=%d body=%s", key, code, raw)
		}
		if body := promotionTestDecodeErr(t, raw); body.Code != "invalid_idempotency_key" {
			t.Fatalf("bad key %q error=%+v", key, body)
		}
	}
}

func TestPromoteApplyLostResponseRecoveryAndSubscriptions(t *testing.T) {
	// Open record + unchanged head → startup reconciliation finalizes aborted;
	// same-key retry returns promotion_aborted (replayed), never auto-applies.
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	key := "lost-open-key"
	req := promotionApplyRequest("data@staging", "data@production", base.ID, key)
	srcRef, _ := promotion.ParseSourceRef(req.Source)
	destRef, _ := promotion.ParseDestinationRef(req.Destination)
	plan, apiErr := d.buildPromotionPlan(client.PromotionPlanRequest{
		Action: promotion.ActionPromote, Source: req.Source, Destination: req.Destination,
		ValidationPolicy: req.ValidationPolicy, MaxDiffFiles: promotion.DefaultMaxDiffFiles,
	}, srcRef, destRef)
	if apiErr != nil {
		t.Fatalf("build plan: %v", apiErr)
	}
	hash, err := promotion.RequestHash(promotion.RequestIdentity{
		Action: promotion.ActionPromote, Source: "data@staging", Destination: "data@production",
		ExpectedDestinationHead: base.ID, ValidationPolicy: promotion.PolicyRequire,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := promotionRecordFromPlan(plan, req, hash, promotion.PromotionID(key), store.Now())
	rec.Status = promotion.StatusOpen
	rec.Destination.PriorHead = base.ID
	rec.Destination.ResultingHead = base.ID
	rec.Result = client.PromotionRecordResult{FromHead: base.ID, ToHead: base.ID}
	if err := d.savePromotionRecord(&rec); err != nil {
		t.Fatal(err)
	}
	code, raw := promotionTestPostApply(t, h, req)
	if code != http.StatusConflict {
		t.Fatalf("aborted retry status=%d body=%s", code, raw)
	}
	abortedErr := promotionTestDecodeErr(t, raw)
	if abortedErr.Code != "promotion_aborted" || !abortedErr.Replayed || abortedErr.PromotionID != promotion.PromotionID(key) {
		t.Fatalf("aborted error = %+v", abortedErr)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("aborted recovery moved head to %q", head)
	}
	abortedRec, ok, _ := promotion.Load(d.state, promotion.PromotionID(key))
	if !ok || abortedRec.Status != promotion.StatusAborted || abortedRec.Error == nil ||
		abortedRec.Error.Code != "promotion_aborted" || abortedRec.Destination.ResultingHead != base.ID {
		t.Fatalf("aborted record = %+v ok=%t", abortedRec, ok)
	}
	if _, ok := d.loadCommitDelivery(publicationKey("data", "production", source.ID)); ok {
		t.Fatal("aborted recovery created a delivery")
	}

	// Open record + head == result → recovery ensures delivery once and
	// finalizes completed; retry/reconcile never duplicates jobs.
	d2, h2, base2, source2 := promotionApplyFixture(t, quality.StatusPassed, true)
	key2 := "lost-cas-key"
	req2 := promotionApplyRequest("data@staging", "data@production", base2.ID, key2)
	srcRef2, _ := promotion.ParseSourceRef(req2.Source)
	destRef2, _ := promotion.ParseDestinationRef(req2.Destination)
	plan2, apiErr := d2.buildPromotionPlan(client.PromotionPlanRequest{
		Action: promotion.ActionPromote, Source: req2.Source, Destination: req2.Destination,
		ValidationPolicy: req2.ValidationPolicy, MaxDiffFiles: promotion.DefaultMaxDiffFiles,
	}, srcRef2, destRef2)
	if apiErr != nil {
		t.Fatalf("build plan2: %v", apiErr)
	}
	hash2, _ := promotion.RequestHash(promotion.RequestIdentity{
		Action: promotion.ActionPromote, Source: "data@staging", Destination: "data@production",
		ExpectedDestinationHead: base2.ID, ValidationPolicy: promotion.PolicyRequire,
	})
	rec2 := promotionRecordFromPlan(plan2, req2, hash2, promotion.PromotionID(key2), store.Now())
	rec2.Status = promotion.StatusOpen
	if _, err := d2.store.RetargetBranchExpected("data", "production", source2.ID, base2.ID); err != nil {
		t.Fatalf("simulate CAS move: %v", err)
	}
	if err := d2.savePromotionRecord(&rec2); err != nil {
		t.Fatal(err)
	}
	// Lost-response discovery by key reconciles the transient record and
	// finalizes it completed with the delivery ensured exactly once.
	byKeyReq := httptest.NewRequest(http.MethodGet, "/api/v1/promotions/by-key/"+key2, nil)
	byKeyRR := httptest.NewRecorder()
	h2.ServeHTTP(byKeyRR, byKeyReq)
	if byKeyRR.Code != http.StatusOK {
		t.Fatalf("by-key recovery status=%d body=%s", byKeyRR.Code, byKeyRR.Body.Bytes())
	}
	discovered := promotionTestDecodeRecord(t, byKeyRR.Body.Bytes())
	if discovered.Status != promotion.StatusCompleted || !discovered.Result.DownstreamTriggered ||
		discovered.Destination.ResultingHead != source2.ID {
		t.Fatalf("by-key recovered record = %+v", discovered)
	}
	code, raw = promotionTestPostApply(t, h2, req2)
	if code != http.StatusOK {
		t.Fatalf("lost CAS recovery status=%d body=%s", code, raw)
	}
	recovered := promotionTestDecodeRecord(t, raw)
	if !recovered.Replayed || recovered.Status != promotion.StatusCompleted || !recovered.Result.DownstreamTriggered ||
		recovered.Destination.ResultingHead != source2.ID {
		t.Fatalf("recovered record = %+v", recovered)
	}
	deliveryKey2 := publicationKey("data", "production", source2.ID)
	if drec, ok := d2.loadCommitDelivery(deliveryKey2); !ok || drec.State != deliveryDelivered {
		t.Fatalf("recovered delivery = %+v ok=%t", drec, ok)
	}
	if jobs := promotionTestJobsFor(d2, "serve"); len(jobs) != 1 {
		t.Fatalf("recovered jobs = %d, want 1", len(jobs))
	}
	// Calling startup reconciliation after completion does not replay.
	before, _ := os.ReadFile(filepath.Join(d2.state, "promotions", promotion.PromotionID(key2)+".json"))
	d2.reconcilePromotionRecords()
	after, _ := os.ReadFile(filepath.Join(d2.state, "promotions", promotion.PromotionID(key2)+".json"))
	if !bytes.Equal(before, after) || len(promotionTestJobsFor(d2, "serve")) != 1 {
		t.Fatal("completed promotion was rewritten or replayed during reconciliation")
	}
	// A second retry is a plain replay and still does not duplicate jobs.
	code, raw = promotionTestPostApply(t, h2, req2)
	if code != http.StatusOK || !promotionTestDecodeRecord(t, raw).Replayed || len(promotionTestJobsFor(d2, "serve")) != 1 {
		t.Fatalf("second retry status=%d body=%s jobs=%d", code, raw, len(promotionTestJobsFor(d2, "serve")))
	}

	// Applied record + head moved elsewhere → conflict, never moved back.
	d3, _, base3, source3 := promotionApplyFixture(t, quality.StatusPassed, false)
	key3 := "lost-applied-external"
	promotionTestBranch(t, d3, "data", "production", base3.ID)
	// Move the destination to a third commit after recording applied.
	other := promotionTestCommit(t, d3, "data", "production", promotionCommitOpts{Writes: map[string]string{"other.txt": "x"}})
	rec3 := promotionRecordFromPlan(plan, promotionApplyRequest("data@staging", "data@production", base3.ID, key3), hash, promotion.PromotionID(key3), store.Now())
	rec3.Status = promotion.StatusApplied
	rec3.ExpectedDestinationHead = base3.ID
	rec3.ResultRevision = source3.ID
	rec3.Destination.PriorHead = base3.ID
	rec3.Destination.ResultingHead = source3.ID
	if err := d3.savePromotionRecord(&rec3); err != nil {
		t.Fatal(err)
	}
	d3.reconcilePromotionRecords()
	rec3after, ok, _ := promotion.Load(d3.state, promotion.PromotionID(key3))
	if !ok || rec3after.Status != promotion.StatusConflict || rec3after.Error == nil ||
		rec3after.Error.Code != "destination_head_changed" || rec3after.Error.CurrentDestinationHead != other.ID {
		t.Fatalf("applied conflict record = %+v ok=%t", rec3after, ok)
	}
	if head, _ := d3.store.BranchHead("data", "production"); head != other.ID {
		t.Fatalf("reconcile changed external head to %q, want %s", head, other.ID)
	}
	if _, ok := d3.loadCommitDelivery(publicationKey("data", "production", source3.ID)); ok {
		t.Fatal("conflict reconciliation created a delivery")
	}
}

func TestPromoteApplyDownstreamDeliveryExactlyOnce(t *testing.T) {
	// Suppressed delivery is promoted and consumed once.
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	deliveryKey := publicationKey("data", "production", source.ID)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: deliveryKey, CommitID: source.ID, Repo: "data", Branch: "production",
		Notify: false, State: deliverySuppressed, CreatedAt: store.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	key := "promote-suppressed-key"
	req := promotionApplyRequest("data@staging", "data@production", base.ID, key)
	code, raw := promotionTestPostApply(t, h, req)
	if code != http.StatusOK {
		t.Fatalf("promote suppressed status=%d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	if rec.Status != promotion.StatusCompleted || rec.Result.DeliveryAction != "promote" || !rec.Result.DownstreamTriggered ||
		rec.Delivery.Action != "promote" || !rec.Delivery.Notify || rec.Delivery.ExistingState != deliverySuppressed {
		t.Fatalf("promote suppressed record = %+v delivery=%+v", rec, rec.Delivery)
	}
	drec, ok := d.loadCommitDelivery(deliveryKey)
	if !ok || drec.State != deliveryDelivered || !drec.Notify {
		t.Fatalf("delivery after promote = %+v ok=%t", drec, ok)
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != 1 {
		t.Fatalf("serve jobs = %d, want 1", len(jobs))
	}
	// Replaying the audit record or retrying the key must not create a
	// second job even if the record is temporarily marked applied.
	rec.Status = promotion.StatusApplied
	rec.CompletedAt = ""
	rec.Result.DownstreamTriggered = false
	if err := d.savePromotionRecord(&rec); err != nil {
		t.Fatal(err)
	}
	code, raw = promotionTestPostApply(t, h, req)
	if code != http.StatusOK {
		t.Fatalf("reconcile delivered retry status=%d body=%s", code, raw)
	}
	again := promotionTestDecodeRecord(t, raw)
	if !again.Replayed || again.Status != promotion.StatusCompleted || again.Result.DeliveryAction != "already_delivered" ||
		again.Result.DownstreamTriggered {
		t.Fatalf("already-delivered reconcile = %+v", again)
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != 1 {
		t.Fatalf("jobs after re-delivery reconcile = %d, want 1", len(jobs))
	}

	// Already-delivered delivery before apply: no new delivery wave/jobs.
	d2, h2, base2, source2 := promotionApplyFixture(t, quality.StatusPassed, true)
	key2 := publicationKey("data", "production", source2.ID)
	if err := d2.saveCommitDelivery(commitDelivery{
		Key: key2, CommitID: source2.ID, Repo: "data", Branch: "production",
		Notify: true, State: deliveryDelivered, CreatedAt: store.Now(), FinishedAt: store.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	code, raw = promotionTestPostApply(t, h2, promotionApplyRequest("data@staging", "data@production", base2.ID, "already-delivered-key"))
	if code != http.StatusOK {
		t.Fatalf("already delivered status=%d body=%s", code, raw)
	}
	rec2 := promotionTestDecodeRecord(t, raw)
	if rec2.Result.DownstreamTriggered || rec2.Result.DeliveryAction != "already_delivered" {
		t.Fatalf("already delivered record result = %+v", rec2.Result)
	}
	if jobs := promotionTestJobsFor(d2, "serve"); len(jobs) != 0 {
		t.Fatalf("already delivered created jobs: %+v", jobs)
	}
}

func TestPromoteApplyMissingEvidenceAndAuditLog(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	// Remove the source blob for a new commit on staging; apply refuses
	// source_evidence_unavailable without moving the ref or writing audit.
	unique := "promotion-missing-blob-content"
	missing := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"gone.txt": unique}})
	_ = source
	if err := os.Remove(d.store.ObjectPath(promotionTestHash(unique))); err != nil {
		t.Fatal(err)
	}
	promotionTestBranch(t, d, "data", "corrupt", missing.ID)
	code, raw := promotionTestPostApply(t, h, promotionApplyRequest("data@corrupt", "data@production", base.ID, "missing-evidence-key"))
	if code != http.StatusConflict {
		t.Fatalf("missing evidence status=%d body=%s", code, raw)
	}
	body := promotionTestDecodeErr(t, raw)
	if body.Code != "source_evidence_unavailable" || len(body.Details) == 0 || body.Details[0].Item != "source_blob" {
		t.Fatalf("missing evidence error = %+v", body)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("missing evidence moved head to %q", head)
	}
	if _, ok := d.loadCommitDelivery(publicationKey("data", "production", missing.ID)); ok {
		t.Fatal("missing evidence created a delivery")
	}

	// Mutation audit log: plan POST is read-only (no record), apply POST is
	// recorded once.
	d2, h2, base2, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	audited := d2.auditHTTP(h2)
	code, raw = promotionTestPostPlanRaw(t, audited, `{"source":"data@staging","destination":"data@production"}`)
	if code != http.StatusOK {
		t.Fatalf("audited plan status=%d body=%s", code, raw)
	}
	if _, err := os.Stat(d2.auditLogPath()); !os.IsNotExist(err) {
		t.Fatalf("read-only plan wrote mutation audit log: %v", err)
	}
	code, raw = promotionTestPostApply(t, audited, promotionApplyRequest("data@staging", "data@production", base2.ID, "audit-log-key"))
	if code != http.StatusOK {
		t.Fatalf("audited apply status=%d body=%s", code, raw)
	}
	b, err := os.ReadFile(d2.auditLogPath())
	if err != nil {
		t.Fatalf("read mutation audit log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 1 {
		t.Fatalf("mutation audit lines = %d, want 1:\n%s", len(lines), b)
	}
	var entry auditRecord
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("decode audit entry: %v", err)
	}
	if entry.Method != http.MethodPost || entry.Path != "/api/v1/promotions" || entry.Status != http.StatusOK {
		t.Fatalf("audit entry = %+v", entry)
	}
}

func TestPromoteApplyHTTPContractAndClient(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	bad := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"empty", "", http.StatusBadRequest, "invalid_request"},
		{"malformed", "{", http.StatusBadRequest, "invalid_request"},
		{"unknown field", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k","bogus":1}`, http.StatusBadRequest, "invalid_request"},
		{"trailing", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k"}{"x":1}`, http.StatusBadRequest, "invalid_request"},
		{"missing source", `{"destination":"data@production","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
		{"missing destination", `{"source":"data@staging","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
		{"missing expect head", `{"source":"data@staging","destination":"data@production","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
		{"malformed expect head", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"xyz","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
		{"malformed expect source", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","expectedSourceCommit":"nope","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
		{"malformed expect plan", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","expectedPlanHash":"ABC","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
		{"missing key", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `"}`, http.StatusBadRequest, "invalid_idempotency_key"},
		{"space key", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","idempotencyKey":" bad"}`, http.StatusBadRequest, "invalid_idempotency_key"},
		{"control key", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"a\u0000b"}`, http.StatusBadRequest, "invalid_idempotency_key"},
		{"invalid policy", `{"source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","validationPolicy":"strict","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_validation_policy"},
		{"invalid source ref", `{"source":"data@staging:path","destination":"data@production","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_source_ref"},
		{"invalid dest ref", `{"source":"data@staging","destination":"data@production:path","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_destination_ref"},
		{"promotionId on promote", `{"source":"data@staging","destination":"data@production","promotionId":"promo-x","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
		{"action rollback", `{"action":"rollback","source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
		{"unknown action", `{"action":"bogus","source":"data@staging","destination":"data@production","expectedDestinationHead":"` + base.ID + `","idempotencyKey":"k"}`, http.StatusBadRequest, "invalid_request"},
	}
	for _, tc := range bad {
		code, raw := promotionTestPostApplyRaw(t, h, tc.body)
		if code != tc.status {
			t.Fatalf("%s: status=%d want %d body=%s", tc.name, code, tc.status, raw)
		}
		if body := promotionTestDecodeErr(t, raw); body.Code != tc.code || body.Error == "" {
			t.Fatalf("%s: error=%+v want code %s", tc.name, body, tc.code)
		}
	}
	if _, err := os.Stat(filepath.Join(d.state, "promotions")); !os.IsNotExist(err) {
		t.Fatalf("syntactically invalid requests created promotion state: %v", err)
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"))
	got, err := cl.ApplyPromotion(promotionApplyRequest("data@staging", "data@production", base.ID, "client-key"))
	if err != nil {
		t.Fatalf("client ApplyPromotion: %v", err)
	}
	if got.ID != promotion.PromotionID("client-key") || got.Status != promotion.StatusCompleted || got.ResultRevision != source.ID || got.Replayed {
		t.Fatalf("client record = %+v", got)
	}
	// Duplicate by key and inspect/list through the client.
	byKey, err := cl.GetPromotionByKey("client-key")
	if err != nil || byKey.ID != got.ID || byKey.Status != promotion.StatusCompleted {
		t.Fatalf("client GetPromotionByKey = %+v err=%v", byKey, err)
	}
	byID, err := cl.InspectPromotion(got.ID)
	if err != nil || byID.ID != got.ID {
		t.Fatalf("client InspectPromotion = %+v err=%v", byID, err)
	}
	list, err := cl.ListPromotions("data@production", promotion.StatusCompleted, 10)
	if err != nil || list.SchemaVersion != 1 || len(list.Promotions) != 1 || list.Truncated || list.Promotions[0].ID != got.ID {
		t.Fatalf("client ListPromotions = %+v err=%v", list, err)
	}
	if _, err := cl.GetPromotionByKey("unknown-key"); err == nil {
		t.Fatal("expected promotion_not_found")
	} else {
		var pe *client.PromotionError
		if !errors.As(err, &pe) || pe.Status != http.StatusNotFound || pe.Code != "promotion_not_found" {
			t.Fatalf("unknown key error = %+v (%v)", pe, err)
		}
	}

	// Structured conflict through the client preserves expected/current,
	// promotion id/key, and replayed on duplicate refusal.
	staleReq := promotionApplyRequest("data@staging", "data@production", base.ID, "client-stale-key")
	_, err = cl.ApplyPromotion(staleReq)
	if err == nil {
		t.Fatal("expected stale conflict")
	}
	var pe *client.PromotionError
	if !errors.As(err, &pe) || pe.Status != http.StatusConflict || pe.Code != "destination_head_changed" ||
		pe.ExpectedDestinationHead != base.ID || pe.CurrentDestinationHead != source.ID ||
		pe.PromotionID != promotion.PromotionID("client-stale-key") || pe.IdempotencyKey != "client-stale-key" || pe.Replayed {
		t.Fatalf("client stale error = %+v (%v)", pe, err)
	}
	var ce *client.Error
	if !errors.As(err, &ce) || ce.Status != http.StatusConflict {
		t.Fatalf("client promotion error did not unwrap to *client.Error: %v", err)
	}
	_, err = cl.ApplyPromotion(staleReq)
	if err == nil {
		t.Fatal("expected replayed stale conflict")
	}
	if !errors.As(err, &pe) || !pe.Replayed || pe.Code != "destination_head_changed" {
		t.Fatalf("client replay error = %+v (%v)", pe, err)
	}

	// Validation refusal through the client preserves blocking evidence.
	_, h2, base2, _ := promotionApplyFixture(t, quality.StatusFailed, false)
	srv2 := httptest.NewServer(h2)
	defer srv2.Close()
	cl2 := client.New(strings.TrimPrefix(srv2.URL, "http://"))
	_, err = cl2.ApplyPromotion(promotionApplyRequest("data@staging", "data@production", base2.ID, "client-validation-key"))
	if err == nil {
		t.Fatal("expected validation refusal")
	}
	if !errors.As(err, &pe) || pe.Status != http.StatusUnprocessableEntity || pe.Code != "validation_failed" ||
		len(pe.Blocking) == 0 || pe.Blocking[0].Code != "validation_failed" {
		t.Fatalf("client validation error = %+v (%v)", pe, err)
	}
}
