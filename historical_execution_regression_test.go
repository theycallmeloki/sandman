package main

// Permanent consolidated reproduction fixtures for historical execution.
// Each test is deterministic, fast, and in-process (or uses the existing
// package seams), and its name carries the behavior invariant. The mapping and
// evidence are documented in docs/contributing/historical-execution-fixtures.md.
//
// The cross-feature scenarios are also exercised end-to-end by
// historical_execution_cross_feature_test.go and the specialized fixtures it
// links; this file supplies the compact permanent fixture entry point for
// every behavior and covers bounded backfill metadata scaling and
// persistent-state ownership.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"sandman/client"
	"sandman/internal/backfill"
	datumplan "sandman/internal/datum"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

// TestReplayVersionCacheIsolatesLiveDedupAndVersions pins the replay cache
// isolation invariant: replay cache state is namespaced away from live dedup, survives
// restart, and its version-aware equivalence key refuses a cache hit from a
// different pipeline version.
func TestReplayVersionCacheIsolatesLiveDedupAndVersions(t *testing.T) {
	d, _, _ := rpNewDaemon(t)
	live := map[string]datumState{
		"d1": {Hash: "input-hash", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: "live-v3"}}},
	}
	if err := d.saveDedup("pipe", live); err != nil {
		t.Fatalf("save live dedup: %v", err)
	}
	livePath := d.dedupPath("pipe")
	liveBefore, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live dedup: %v", err)
	}
	replay := map[string]datumState{
		"d1": {Hash: "input-hash", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: "replay-v1"}}},
	}
	if err := d.saveDedupNamespace("pipe", "replay-orig-1", replay); err != nil {
		t.Fatalf("save replay dedup namespace: %v", err)
	}
	cachePath := d.dedupNamespacePath("pipe", "replay-orig-1")
	if cachePath == livePath {
		t.Fatalf("replay cache path %q collides with live dedup path", cachePath)
	}
	if got := d.loadDedup("pipe"); got["d1"].Files[0].Hash != "live-v3" {
		t.Fatalf("live dedup changed by replay cache write: %+v", got)
	}
	if got := d.loadDedupNamespace("pipe", "replay-orig-1"); got["d1"].Files[0].Hash != "replay-v1" {
		t.Fatalf("replay namespace lookup = %+v, want replay-v1", got)
	}
	liveAfter, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live dedup after replay write: %v", err)
	}
	if !bytes.Equal(liveBefore, liveAfter) {
		t.Fatal("replay cache write modified the live dedup file")
	}

	restarted := &daemon{state: d.state, name: "replay-cache-restarted", store: d.store, running: map[string]*runningJob{}}
	if got := restarted.loadDedupNamespace("pipe", "replay-orig-1"); got["d1"].Files[0].Hash != "replay-v1" {
		t.Fatalf("replay cache after restart = %+v, want replay-v1", got)
	}
	if got := restarted.loadDedup("pipe"); got["d1"].Files[0].Hash != "live-v3" {
		t.Fatalf("live dedup after restart = %+v, want live-v3", got)
	}

	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "pipe",
			Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "true"}},
			Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
		},
		Version:    1,
		SpecCommit: "spec-v1",
	}
	digest := reproDigest
	recV1 := &jobRec{
		ID: "job-v1", Pipeline: "pipe", Version: 1, SpecCommit: "spec-v1",
		Transform: pl.Pipeline.Transform, Image: "alpine:3.21", ImageDigest: &digest,
	}
	idV1 := computeJobExecutionIdentity(pl, recV1)
	if !idV1.Complete() || idV1.PipelineVersion != 1 || idV1.Key() == "" {
		t.Fatalf("v1 execution identity = %+v, want complete v1 key", idV1)
	}
	stamped := datumState{Hash: "input-hash", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: "replay-v1"}}}
	stamped.SetExecutionIdentity(idV1)
	cache := map[string]datumState{"d1": stamped}
	dt := datum{ID: "d1", Hash: "input-hash"}
	if !datumplan.HistoricalHit(cache, false, dt, idV1) {
		t.Fatal("same version/identity must hit the historical cache")
	}
	if datumplan.HistoricalHit(cache, true, dt, idV1) {
		t.Fatal("reprocess must bypass the historical cache")
	}
	plV2 := pl
	plV2.Version = 2
	plV2.SpecCommit = "spec-v2"
	recV2 := *recV1
	recV2.Version = 2
	recV2.SpecCommit = "spec-v2"
	idV2 := computeJobExecutionIdentity(plV2, &recV2)
	if idV2.Key() == idV1.Key() {
		t.Fatal("pipeline version change did not change the execution identity key")
	}
	if datumplan.HistoricalHit(cache, false, dt, idV2) {
		t.Fatal("v2 execution reused a v1 historical cache entry")
	}
}

// TestBackfillEgressNeverTouchesLiveDestination pins egress isolation:
// an accepted historical backfill carries a disabled-egress historical policy
// and leaves the configured live egress destination byte-identical.
func TestBackfillEgressNeverTouchesLiveDestination(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	egressDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(egressDir, "sentinel.txt"), []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	egressBefore := histReadDirSnapshot(t, egressDir)

	p := client.Pipeline{
		Name: "backfill-egress-pipe",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cat "${src}/f.txt" > "${OUT}/out.txt"`},
		},
		Input:  &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		Egress: &client.Egress{URL: "file://" + egressDir},
	}
	bfCreatePipe(t, d, p)
	cm := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "historical"})
	liveHead := st.HeadCommit(p.Name, "master")

	rec, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: cm.ID, To: cm.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("start backfill: %v", err)
	}
	if rec.SideEffects == nil || !rec.SideEffects.Historical || rec.SideEffects.EgressEnabled {
		t.Fatalf("historical side-effect policy = %+v, want historical with egress disabled", rec.SideEffects)
	}
	if err := rec.SideEffects.Validate(); err != nil {
		t.Fatalf("historical side-effect policy invalid: %v", err)
	}
	c := bfServer(t, d)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 || final.Items[0].OutputCommit == "" {
		t.Fatalf("backfill final = %+v", final)
	}
	if got := st.HeadCommit(p.Name, "master"); got != liveHead {
		t.Fatalf("backfill moved live output branch head: %s -> %s", liveHead, got)
	}
	if got, err := st.GetFile(final.Items[0].OutputCommit, "out.txt"); err != nil || string(got) != "historical" {
		t.Fatalf("isolated backfill output = %q, %v; want historical", got, err)
	}
	if got := histReadDirSnapshot(t, egressDir); !reflect.DeepEqual(got, egressBefore) {
		t.Fatalf("backfill changed live egress destination:\nbefore=%v\nafter=%v", egressBefore, got)
	}
}

// TestProjectApplyLostResponseRecoversFinishedOutcome
// pins lost-response recovery: a lost finish response leaves one coherent server-owned
// deployment that is discoverable by transaction id and idempotency key,
// and a same-key retry does not create a second repository or version.
func TestProjectApplyLostResponseRecoversFinishedOutcome(t *testing.T) {
	d := newTxParityDaemon(t)
	var dropped atomic.Bool
	api := d.apiHandler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !dropped.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/finish") {
			dropped.Store(true)
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, r)
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			t.Errorf("fixture could not hijack finish response")
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))

	fixtureIdem := "project-apply-lost-response-idempotency"
	fixtureHash := "project-apply-lost-response-hash"
	req := client.DeploymentRequest{
		IdempotencyKey: fixtureIdem,
		RequestHash:    fixtureHash,
		Project:        "project-apply-lost-response",
		Repos:          []string{"project-apply-raw"},
	}
	start, err := c.StartDeployment(req)
	if err != nil {
		t.Fatalf("StartDeployment: %v", err)
	}
	if start.Status != client.DeploymentStatusOpen || start.ID == "" {
		t.Fatalf("start outcome = %+v", start)
	}
	tx := start.ID
	spec := client.Pipeline{
		Name:      "project-apply-train",
		Transform: txParityTransform(),
		Input:     &client.Input{Name: "raw", Repo: "project-apply-raw", Glob: "/*"},
	}
	if err := c.CreatePipelineTx(spec, tx); err != nil {
		t.Fatalf("CreatePipelineTx: %v", err)
	}
	if _, err := c.FinishDeployment(tx); err == nil || !client.IsAmbiguousCompletion(err) {
		t.Fatalf("lost finish response error = %v, want ambiguous completion", err)
	}
	if !dropped.Load() {
		t.Fatal("finish response was not dropped by the fixture server")
	}

	byID, err := c.GetTransactionOutcome(tx)
	if err != nil || byID.Status != client.DeploymentStatusFinished || byID.ID != tx {
		t.Fatalf("outcome by transaction id = %+v (err %v), want finished %s", byID, err, tx)
	}
	byKey, err := c.GetDeployment(req.IdempotencyKey)
	if err != nil || byKey.Status != client.DeploymentStatusFinished || byKey.ID != tx {
		t.Fatalf("outcome by idempotency key = %+v (err %v), want finished %s", byKey, err, tx)
	}
	if _, err := c.InspectRepo("project-apply-raw"); err != nil {
		t.Fatalf("required input repo missing after lost response: %v", err)
	}
	if _, err := c.InspectRepo("project-apply-train"); err != nil {
		t.Fatalf("output repo missing after lost response: %v", err)
	}
	pi, err := c.InspectPipeline("project-apply-train")
	if err != nil || pi.Version != 1 {
		t.Fatalf("pipeline after lost response = %+v (err %v), want version 1", pi, err)
	}

	retry, err := c.StartDeployment(req)
	if err != nil {
		t.Fatalf("same-key retry after lost response: %v", err)
	}
	if !retry.Idempotent || retry.ID != tx || retry.Status != client.DeploymentStatusFinished {
		t.Fatalf("same-key retry outcome = %+v, want idempotent finished %s", retry, tx)
	}
	piAfter, err := c.InspectPipeline("project-apply-train")
	if err != nil || piAfter.Version != 1 {
		t.Fatalf("retry changed pipeline version: %+v (err %v)", piAfter, err)
	}
}

// TestMultiInputBackfillRejectsMissingSideAndProcessesExpectedDatums
// pins multi-input backfill pairing: an unresolved multi-input side is rejected explicitly (never a
// zero-datum success), while a complete original cross resolution processes
// the full expected Cartesian product.
func TestMultiInputBackfillRejectsMissingSideAndProcessesExpectedDatums(t *testing.T) {
	t.Run("explicit join missing side rejected without record or job", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		for _, repo := range []string{"src", "side"} {
			if err := st.CreateRepo(repo); err != nil {
				t.Fatal(err)
			}
		}
		bfCreatePipe(t, d, client.Pipeline{
			Name:      "multi-input-join",
			Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Join: []client.Input{
				{Name: "a", Repo: "src", Branch: "master", Glob: "/(*)", JoinOn: "$1"},
				{Name: "b", Repo: "side", Branch: "master", Glob: "/(*)", JoinOn: "$1"},
			}},
			OutputBranch: "master",
		})
		c1 := ibCommit(t, st, "src", "master", map[string]string{"k1": "1", "k2": "2"})
		if _, err := d.startBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
			InputPolicy: client.BackfillInputPolicyExplicit,
		}); err == nil || (!strings.Contains(err.Error(), "explicit") && !strings.Contains(err.Error(), "pairing")) {
			t.Fatalf("missing explicit side error = %v, want explicit rejection", err)
		}
		if recs := bfWaitRecords(d); len(recs) != 0 {
			t.Fatalf("rejected multi-input backfill persisted %d record(s): %+v", len(recs), recs)
		}
		if jobs := d.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("rejected multi-input backfill created jobs: %+v", jobs)
		}
	})

	t.Run("original cross processes full expected cartesian product", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		for _, repo := range []string{"src", "side"} {
			if err := st.CreateRepo(repo); err != nil {
				t.Fatal(err)
			}
		}
		bfCreatePipe(t, d, client.Pipeline{
			Name:      "multi-input-cross",
			Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Cross: []client.Input{
				{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
				{Name: "side", Repo: "side", Branch: "master", Glob: "/*"},
			}},
			OutputBranch: "master",
		})
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a1.txt": "A1", "a2.txt": "A2"})
		s1 := ibCommit(t, st, "side", "master", map[string]string{"b1.txt": "B1", "b2.txt": "B2"})
		bfSeedHistoricalJob(t, d, "multi-input-cross", map[string]client.Commit{"src@master": c1, "side@master": s1})

		rec, err := d.startBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		})
		if err != nil {
			t.Fatalf("startBackfill: %v", err)
		}
		if len(rec.Items) != 1 || len(rec.Items[0].InputBindings) != 2 {
			t.Fatalf("accepted cross item bindings = %+v, want both sides", rec.Items)
		}
		byKey := bfItemBindings(t, rec.Items[0].InputBindings)
		if byKey["src"].Commit != c1.ID || byKey["side"].Commit != s1.ID {
			t.Fatalf("cross bindings = %+v, want src=%s side=%s", byKey, c1.ID, s1.ID)
		}
		c := bfServer(t, d)
		final := waitBackfill(t, c, rec.ID, nil)
		if final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 {
			t.Fatalf("cross backfill final = %+v", final)
		}
		jr, err := d.loadJobRec(final.Items[0].JobID)
		if err != nil {
			t.Fatal(err)
		}
		if jr.State != stateSuccess || jr.Processed != 4 || jr.Failed != 0 {
			t.Fatalf("cross job = %s processed=%d failed=%d, want success with 4 datums", jr.State, jr.Processed, jr.Failed)
		}
	})
}

// TestBackupPreservesBackfillExecutionProgress pins backfill backup progress:
// the backup archive carries the chunked backfill record and restore
// preserves its state, items, progress, and output evidence.
func TestBackupPreservesBackfillExecutionProgress(t *testing.T) {
	d := maNewDaemon(t)
	rec := &client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "backfill-progress",
		State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		InputPolicy: "original", CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{
			{
				Pipeline: "proc", Revision: "rev-done", Branch: "master",
				DestinationBranch: "backfill", State: client.BackfillItemSuccess,
				JobID: "backfill-progress-job-1", OutputCommit: "backfill-progress-output",
				Provenance: []string{"rev-done", "backfill-progress-output"},
			},
			{
				Pipeline: "proc", Revision: "rev-running", Branch: "master",
				DestinationBranch: "backfill", State: client.BackfillItemRunning,
				JobID: "backfill-progress-job-2", Provenance: []string{"rev-running"},
			},
			{
				Pipeline: "proc", Revision: "rev-pending", Branch: "master",
				DestinationBranch: "backfill", State: client.BackfillItemPending,
				Provenance: []string{"rev-pending"},
			},
		},
		Warnings: []string{},
	}
	if err := d.saveBackfill(rec); err != nil {
		t.Fatalf("save backfill: %v", err)
	}
	want, err := d.loadBackfill(rec.ID)
	if err != nil {
		t.Fatalf("load source backfill: %v", err)
	}

	out := httptest.NewRecorder()
	if err := d.backupH(out, httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := out.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup archive: %v", err)
	}
	files := backupFilesForTest(t, archive)
	if _, ok := files["backfills/"+rec.ID+".json"]; !ok {
		t.Fatalf("backup archive missing backfill manifest backfills/%s.json", rec.ID)
	}
	nested := 0
	for rel := range files {
		if strings.HasPrefix(rel, "backfills/"+rec.ID+"/") {
			nested++
		}
	}
	if nested == 0 {
		t.Fatalf("backup archive missing chunked layout under backfills/%s/", rec.ID)
	}

	restoreDir := t.TempDir()
	extractBackupForTest(t, restoreDir, archive)
	restored := &daemon{
		state: restoreDir, name: "backfill-progress-restored",
		store: store.New(restoreDir), running: map[string]*runningJob{},
	}
	got, err := restored.loadBackfill(rec.ID)
	if err != nil {
		t.Fatalf("load restored backfill: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("restored backfill = %+v, want %+v", got, want)
	}
	if got.State != client.BackfillStateRunning || got.Progress.Success != 1 || got.Progress.Running != 1 || got.Progress.Pending != 1 {
		t.Fatalf("restored backfill progress = %s %+v, want running with success/running/pending = 1/1/1", got.State, got.Progress)
	}
	if len(got.Items) != 3 || got.Items[0].OutputCommit != "backfill-progress-output" || got.Items[1].JobID != "backfill-progress-job-2" {
		t.Fatalf("restored backfill items = %+v", got.Items)
	}
}

// TestCancellingBackfillConvergesAcrossRestarts pins cancellation convergence:
// cancelling with a dispatching item that has no durable job and pending
// items converges to terminal cancelled with no running/pending work, and
// repeated restarts remain terminal without creating jobs.
func TestCancellingBackfillConvergesAcrossRestarts(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	rec := &client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "cancel-backfill",
		State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		InputPolicy: "original", CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{
			{
				Pipeline: "proc", Revision: "rev-dispatch", Branch: "master",
				DestinationBranch: "backfill", State: client.BackfillItemDispatching,
				JobID: "cancel-backfill-missing-job", Provenance: []string{"rev-dispatch"},
			},
			{
				Pipeline: "proc", Revision: "rev-pending", Branch: "master",
				DestinationBranch: "backfill", State: client.BackfillItemPending,
				Provenance: []string{"rev-pending"},
			},
		},
		Warnings: []string{},
	}
	if err := d.saveBackfill(rec); err != nil {
		t.Fatalf("save backfill: %v", err)
	}
	cancelled, err := d.cancelBackfill(rec.ID)
	if err != nil {
		t.Fatalf("cancelBackfill: %v", err)
	}
	if cancelled.State != client.BackfillStateCancelled || cancelled.Progress.Running != 0 ||
		cancelled.Progress.Pending != 0 || cancelled.Progress.Skipped != 2 || cancelled.Progress.Total != 2 {
		t.Fatalf("cancelled backfill = %+v, want terminal cancelled with 2 skipped and no active work", cancelled)
	}
	if _, err := d.loadJobRec("cancel-backfill-missing-job"); !os.IsNotExist(err) {
		t.Fatalf("cancelled dispatching item unexpectedly has a durable job: %v", err)
	}
	if jobs := d.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("cancel created jobs: %+v", jobs)
	}

	for i := range 3 {
		restarted := &daemon{
			state: d.state, name: "cancel-backfill-restarted",
			store: st, runner: &processRunner{}, running: map[string]*runningJob{},
		}
		restarted.resumeBackfills()
		got, err := restarted.inspectBackfill(rec.ID)
		if err != nil {
			t.Fatalf("restart %d inspect: %v", i, err)
		}
		if got.State != client.BackfillStateCancelled || got.Progress.Running != 0 ||
			got.Progress.Pending != 0 || got.Progress.Skipped != 2 {
			t.Fatalf("restart %d backfill = %+v, want terminal cancelled with 2 skipped", i, got)
		}
		if _, err := restarted.loadJobRec("cancel-backfill-missing-job"); !os.IsNotExist(err) {
			t.Fatalf("restart %d created ghost job: %v", i, err)
		}
		if jobs := restarted.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("restart %d created jobs: %+v", i, jobs)
		}
	}
}

// TestBackfillUsesFrozenVersionAfterUpdateAndRestart
// pins frozen execution identity: an accepted backfill executes its frozen pipeline version, spec
// commit, image, and transform after the live pipeline is updated and the
// daemon restarts before dispatch.
func TestBackfillUsesFrozenVersionAfterUpdateAndRestart(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	p := client.Pipeline{
		Name: "frozen-version-backfill",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf v1 > "${OUT}/out.txt"`},
		},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	}
	bfCreatePipe(t, d, p)
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
	req := client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	}
	plan, err := backfill.BuildPlan(daemonBackfillClient{d: d}, backfillRequestFromClient(req))
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	if err := validateBackfillPlanFrozen(plan); err != nil {
		t.Fatalf("validate frozen backfill plan: %v", err)
	}
	rec := buildBackfillRecordFromPlan(plan, "frozen-version-backfill-record", now())
	if err := d.saveBackfill(rec); err != nil {
		t.Fatalf("save frozen backfill record: %v", err)
	}
	v1, err := d.loadPipeline("frozen-version-backfill")
	if err != nil {
		t.Fatalf("load pipeline v1: %v", err)
	}

	updater := &daemon{
		state: d.state, name: "frozen-version-backfill-updater", store: st,
		runner: &processRunner{}, running: map[string]*runningJob{},
	}
	existing, err := updater.loadPipeline("frozen-version-backfill")
	if err != nil {
		t.Fatalf("load pipeline for update: %v", err)
	}
	v2Spec := p
	v2Spec.Update = true
	v2Spec.Transform = &client.Transform{
		Image: "alpine:3.22",
		Cmd:   []string{"sh", "-c", `printf v2 > "${OUT}/out.txt"`},
	}
	updated, err := updater.applyUpdate(existing, v2Spec, updater.directPipelineScope())
	if err != nil {
		t.Fatalf("applyUpdate: %v", err)
	}
	if updated.Version != 2 || updated.SpecCommit == v1.SpecCommit {
		t.Fatalf("pipeline update = v%d spec %q, want v2 with a new spec commit", updated.Version, updated.SpecCommit)
	}

	restarted := &daemon{
		state: d.state, name: "frozen-version-backfill-restarted", store: st,
		runner: &processRunner{}, running: map[string]*runningJob{},
	}
	restarted.resumeBackfills()
	c := bfServer(t, restarted)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 {
		t.Fatalf("restarted backfill final = %+v", final)
	}
	it := final.Items[0]
	jr, err := restarted.loadJobRec(it.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if jr.Version != 1 || jr.SpecCommit != v1.SpecCommit || jr.Image != "alpine:3.21" {
		t.Fatalf("dispatched job = v%d spec %q image %q, want frozen v1 %q alpine:3.21",
			jr.Version, jr.SpecCommit, jr.Image, v1.SpecCommit)
	}
	if jr.Transform == nil || !strings.Contains(strings.Join(jr.Transform.Cmd, " "), "v1") {
		t.Fatalf("dispatched job transform = %+v, want frozen v1", jr.Transform)
	}
	destHead := st.HeadCommit("frozen-version-backfill", "backfill")
	if got, err := st.GetFile(destHead, "out.txt"); err != nil || string(got) != "v1" {
		t.Fatalf("backfill destination output = %q, %v; want frozen v1", got, err)
	}
}

// TestFailedOnlyReplayCarriesOnlyOriginalImmutableOutputs
// pins failed-only replay carry: failed-only carry reads the original job's immutable per-datum
// results (never mutable live dedup), rejects mismatched execution identity,
// and reports missing original evidence explicitly.
func TestFailedOnlyReplayCarriesOnlyOriginalImmutableOutputs(t *testing.T) {
	identity := client.ExecutionIdentity{
		PipelineVersion:     1,
		SpecCommit:          "spec-v1",
		TransformHash:       "transform-v1",
		ImageDigest:         reproDigest,
		ExecutionConfigHash: "config-v1",
	}
	if !identity.Complete() {
		t.Fatalf("fixture identity incomplete: %+v", identity)
	}
	origState := datumState{
		Hash: "input-a", Outcome: stateSuccess,
		Files: []fileRef{{Path: "a.txt", Hash: "orig-immutable-blob", Size: 5}},
	}
	origState.SetExecutionIdentity(identity)
	orig := &jobRec{
		ID: "failed-only-replay-orig", Pipeline: "p", Version: 1, SpecCommit: "spec-v1",
		OutputCommit: "orig-output-commit",
		DatumResults: map[string]datumState{"a.txt": origState},
	}

	// Mutable live dedup holds newer bytes for the same datum; carry must
	// still yield the original immutable result.
	d, _, _ := rpNewDaemon(t)
	live := map[string]datumState{
		"a.txt": {
			Hash: "input-a", Outcome: stateSuccess,
			Files: []fileRef{{Path: "a.txt", Hash: "mutable-live-blob", Size: 11}},
		},
	}
	if err := d.saveDedup("p", live); err != nil {
		t.Fatalf("save mutable live dedup: %v", err)
	}

	carried, evidence, err := datumplan.CarryResult(orig, identity, "a.txt")
	if err != nil {
		t.Fatalf("carry original immutable datum: %v", err)
	}
	if !evidence.Verified || evidence.OriginalJobID != orig.ID ||
		evidence.OriginalOutputCommit != orig.OutputCommit || len(evidence.Files) != 1 ||
		evidence.Files[0].Hash != "orig-immutable-blob" {
		t.Fatalf("carried evidence = %+v, want verified original immutable blob", evidence)
	}
	if len(carried.Files) != 1 || carried.Files[0].Hash != "orig-immutable-blob" ||
		carried.CarriedFromJob != orig.ID || carried.CarriedFromOutputCommit != orig.OutputCommit ||
		carried.OutputCommit != "" {
		t.Fatalf("carried datum state = %+v, want original immutable files and source provenance", carried)
	}

	wrong := identity
	wrong.PipelineVersion = 2
	if _, badEvidence, err := datumplan.CarryResult(orig, wrong, "a.txt"); err == nil {
		t.Fatalf("mismatched execution identity was carried: %+v", badEvidence)
	} else if !strings.Contains(err.Error(), "execution identity mismatch") {
		t.Fatalf("mismatched identity error = %v, want execution identity mismatch", err)
	}

	legacy := &jobRec{ID: "failed-only-replay-legacy", Pipeline: "p", Version: 1, OutputCommit: "legacy-output"}
	if _, _, err := datumplan.CarryResult(legacy, identity, "a.txt"); err == nil {
		t.Fatal("legacy job without immutable datum results silently carried output instead of reporting unavailable evidence")
	}
}

// backfillFixtureLayout is one synthetic chunked backfill layout plus a
// snapshot of every file under <state>/backfills.
type backfillFixtureLayout struct {
	d             *daemon
	manifest      *backfill.Manifest
	meta          *backfill.PlanMeta
	files         map[string][]byte
	manifestBytes int64
	totalBytes    int64
}

func snapshotBackfillFixtureFiles(t *testing.T, state string) map[string][]byte {
	t.Helper()
	root := filepath.Join(state, "backfills")
	out := map[string][]byte{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot backfill layout: %v", err)
	}
	return out
}

func buildBackfillFixtureLayout(t *testing.T, n int) backfillFixtureLayout {
	t.Helper()
	state := t.TempDir()
	d := &daemon{state: state, name: "bounded-backfill-metadata"}
	rec := backfillBenchRecord(n)
	if err := d.saveBackfill(rec); err != nil {
		t.Fatalf("save backfill layout (%d items): %v", n, err)
	}
	st := d.backfillStore()
	manifest, err := st.LoadManifest(rec.ID)
	if err != nil {
		t.Fatalf("load seeded manifest (%d items): %v", n, err)
	}
	meta, err := st.LoadPlanMeta(rec.ID, manifest.Generation)
	if err != nil {
		t.Fatalf("load seeded plan meta (%d items): %v", n, err)
	}
	info, err := os.Stat(d.backfillPath(rec.ID))
	if err != nil {
		t.Fatalf("stat seeded manifest (%d items): %v", n, err)
	}
	files := snapshotBackfillFixtureFiles(t, state)
	var total int64
	for _, b := range files {
		total += int64(len(b))
	}
	return backfillFixtureLayout{
		d: d, manifest: manifest, meta: meta, files: files,
		manifestBytes: info.Size(), totalBytes: total,
	}
}

// TestBackfillMetadataStaysBoundedInChunkedLayout pins
// bounded chunked backfill metadata with bounded synthetic fixtures: the manifest/plan are item-count
// independent, a single-item progress update rewrites only the compact
// manifest and one bounded progress chunk (never plan chunks or the full
// record), and the updated item round-trips.
func TestBackfillMetadataStaysBoundedInChunkedLayout(t *testing.T) {
	const smallN = 256
	const largeN = 1024
	small := buildBackfillFixtureLayout(t, smallN)
	large := buildBackfillFixtureLayout(t, largeN)

	if small.manifest.Plan.Total != smallN || small.manifest.Plan.ChunkSize != backfill.DefaultPlanChunkSize ||
		small.manifest.Plan.Chunks != 1 {
		t.Fatalf("small plan index = %+v, want total %d chunkSize %d chunks 1", small.manifest.Plan, smallN, backfill.DefaultPlanChunkSize)
	}
	wantChunks := (largeN + backfill.DefaultPlanChunkSize - 1) / backfill.DefaultPlanChunkSize
	if large.manifest.Plan.Total != largeN || large.manifest.Plan.ChunkSize != backfill.DefaultPlanChunkSize ||
		large.manifest.Plan.Chunks != wantChunks {
		t.Fatalf("large plan index = %+v, want total %d chunkSize %d chunks %d", large.manifest.Plan, largeN, backfill.DefaultPlanChunkSize, wantChunks)
	}
	const manifestCap = 8 * 1024
	if small.manifestBytes > manifestCap || large.manifestBytes > manifestCap {
		t.Fatalf("manifest size small=%d large=%d exceeds bounded %d bytes", small.manifestBytes, large.manifestBytes, manifestCap)
	}
	delta := large.manifestBytes - small.manifestBytes
	if delta < 0 {
		delta = -delta
	}
	if delta > 1024 {
		t.Fatalf("manifest grew %d bytes with item count (%d -> %d), want item-count independent", delta, small.manifestBytes, large.manifestBytes)
	}
	if large.totalBytes > int64(largeN)*1024+8192 {
		t.Fatalf("chunked layout bytes = %d for %d items, want bounded <= ~1 KiB/item plus fixed overhead", large.totalBytes, largeN)
	}
	if large.manifestBytes*4 >= large.totalBytes {
		t.Fatalf("manifest %d bytes is not a compact fraction of layout %d bytes", large.manifestBytes, large.totalBytes)
	}

	st := large.d.backfillStore()
	lastIdx := largeN - 1
	beforeItem, err := st.LoadItem(backfillBenchID, large.manifest, large.meta, lastIdx)
	if err != nil {
		t.Fatalf("load last item before update: %v", err)
	}
	if beforeItem.State != client.BackfillItemPending {
		t.Fatalf("last item before update = %s, want pending", beforeItem.State)
	}
	outcome := backfillItemOutcome{
		Index: lastIdx, State: client.BackfillItemSuccess,
		JobID: "bounded-backfill-metadata-job", OutputCommit: "bounded-backfill-metadata-output",
		Provenance: []string{"bounded-backfill-metadata-rev", "bounded-backfill-metadata-output"},
		Started:    "2026-01-01T00:00:01Z", Finished: "2026-01-01T00:00:02Z",
	}
	updated, err := large.d.applyBackfillItemOutcomes(backfillBenchID, []backfillItemOutcome{outcome})
	if err != nil {
		t.Fatalf("apply single item outcome: %v", err)
	}
	if updated.Counts.Success != 1 || updated.ActiveCount() != 1 {
		t.Fatalf("updated manifest counts = %+v active=%d, want success 1 active 1", updated.Counts, updated.ActiveCount())
	}

	after := snapshotBackfillFixtureFiles(t, large.d.state)
	for rel := range large.files {
		if _, ok := after[rel]; !ok {
			t.Fatalf("single-item update removed layout file %q", rel)
		}
	}
	changed := map[string]int{}
	for rel, b := range after {
		old, ok := large.files[rel]
		if ok && bytes.Equal(old, b) {
			continue
		}
		changed[rel] = len(b)
	}
	manifestRel := backfillBenchID + ".json"
	progressRel := fmt.Sprintf("%s/gen-%06d/progress/%06d.json",
		backfillBenchID, large.manifest.Generation, lastIdx/backfill.DefaultPlanChunkSize)
	if len(changed) != 2 || changed[manifestRel] == 0 || changed[progressRel] == 0 {
		t.Fatalf("single-item update changed %v, want only %q and %q", changed, manifestRel, progressRel)
	}
	var changedBytes int64
	for rel, size := range changed {
		if !strings.HasPrefix(rel, backfillBenchID+"/") && rel != manifestRel {
			t.Fatalf("unexpected changed path %q", rel)
		}
		if strings.Contains(rel, "/plan/") {
			t.Fatalf("single-item update rewrote immutable plan file %q", rel)
		}
		changedBytes += int64(size)
	}
	if changedBytes*4 >= large.totalBytes {
		t.Fatalf("single-item update rewrote %d of %d layout bytes, want bounded chunk+manifest only", changedBytes, large.totalBytes)
	}

	m2, err := st.LoadManifest(backfillBenchID)
	if err != nil {
		t.Fatalf("reload manifest after update: %v", err)
	}
	meta2, err := st.LoadPlanMeta(backfillBenchID, m2.Generation)
	if err != nil {
		t.Fatalf("reload plan meta after update: %v", err)
	}
	afterItem, err := st.LoadItem(backfillBenchID, m2, meta2, lastIdx)
	if err != nil {
		t.Fatalf("reload updated item: %v", err)
	}
	if afterItem.State != client.BackfillItemSuccess || afterItem.JobID != "bounded-backfill-metadata-job" ||
		afterItem.OutputCommit != "bounded-backfill-metadata-output" ||
		!slices.Contains(afterItem.Provenance, "bounded-backfill-metadata-rev") {
		t.Fatalf("updated item = %+v, want persisted success evidence", afterItem)
	}
}

// TestStateOwnershipRegistryGovernsBackupExclusionsAndReset
// pins state ownership registry enforcement: every persistent state root is declared and validated, backup
// inventory/exclusions and reset follow the registry, secret and
// rebuildable-excluded roots stay out of backups, and undeclared state roots
// are detected.
func TestStateOwnershipRegistryGovernsBackupExclusionsAndReset(t *testing.T) {
	if err := stateinventory.Validate(); err != nil {
		t.Fatalf("state ownership registry validation: %v", err)
	}
	for _, root := range stateinventory.RequiredDaemonRoots() {
		if _, ok := stateinventory.Lookup(root); !ok {
			t.Fatalf("required persistent state root %q is undeclared", root)
		}
	}

	d, state := registryTestDaemon(t)
	for _, e := range stateinventory.All() {
		p := filepath.Join(state, e.Name)
		if e.Kind == stateinventory.KindFile {
			if err := os.WriteFile(p, []byte("state-"+e.Name), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if e.Name == stateinventory.RootRepos || e.Name == stateinventory.RootTags {
			continue // store-owned roots are covered by the store backup capture
		}
		content := "state-" + e.Name
		if e.Name == stateinventory.RootSecrets {
			content = "backup-ownership-secret-value"
		}
		if err := os.WriteFile(filepath.Join(p, "marker"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	jobDir := filepath.Join(state, stateinventory.RootJobs, "backup-ownership-job")
	if err := os.MkdirAll(filepath.Join(jobDir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "job.json"), []byte(`{"id":"backup-ownership-job"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "secrets", "0"), []byte("backup-ownership-secret-value"), 0o644); err != nil {
		t.Fatal(err)
	}

	if undeclared, err := findUndeclaredStateRoots(state); err != nil || len(undeclared) != 0 {
		t.Fatalf("declared state roots flagged: %v (err %v)", undeclared, err)
	}
	if err := os.MkdirAll(filepath.Join(state, "backup-ownership-undeclared-state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if undeclared, err := findUndeclaredStateRoots(state); err != nil || len(undeclared) != 1 ||
		!strings.Contains(undeclared[0], "backup-ownership-undeclared-state") {
		t.Fatalf("undeclared state root detection = %v (err %v), want the synthetic root flagged", undeclared, err)
	}
	if err := os.RemoveAll(filepath.Join(state, "backup-ownership-undeclared-state")); err != nil {
		t.Fatal(err)
	}

	out := httptest.NewRecorder()
	if err := d.backupH(out, httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := out.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup archive: %v", err)
	}
	files := backupFilesForTest(t, archive)
	var manifest backupManifest
	if err := json.Unmarshal(files[backupManifestName], &manifest); err != nil {
		t.Fatalf("decode backup manifest: %v", err)
	}
	if !slices.Equal(manifest.State, stateinventory.BackupRoots()) {
		t.Fatalf("backup manifest state = %v, want registry backup roots %v", manifest.State, stateinventory.BackupRoots())
	}
	if !slices.Equal(manifest.Excluded, stateinventory.BackupExclusions()) {
		t.Fatalf("backup manifest excluded = %v, want registry exclusions %v", manifest.Excluded, stateinventory.BackupExclusions())
	}
	if _, ok := files["backfills/marker"]; !ok {
		t.Fatal("backup archive missing declared authoritative backfills root")
	}
	if _, ok := files["jobs/backup-ownership-job/job.json"]; !ok {
		t.Fatal("backup archive missing authoritative job record")
	}
	for _, forbidden := range []string{
		"secrets/marker", "replay-dedup/marker", "indexes/marker",
		"registry", "peers", "jobs/backup-ownership-job/secrets/0",
	} {
		if _, ok := files[forbidden]; ok {
			t.Errorf("backup archive included excluded path %q", forbidden)
		}
	}
	for rel, data := range files {
		if strings.Contains(string(data), "backup-ownership-secret-value") {
			t.Fatalf("backup archive entry %q leaked secret material", rel)
		}
	}

	if err := d.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	for _, e := range stateinventory.All() {
		if e.Reset.Behavior != stateinventory.ResetWipe {
			continue
		}
		p := filepath.Join(state, e.Name)
		if e.Name == stateinventory.RootRepos {
			if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
				t.Fatalf("reset did not recreate repos root: %v", err)
			}
			continue
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("reset left declared wipe root %q behind (err=%v)", e.Name, err)
		}
	}
}
