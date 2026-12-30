package main

// Historical-execution cross-feature regressions and consolidated
// reproduction fixtures.
//
// Every test here is deterministic, runs on the in-process process runner
// or package seams already used by the surrounding suite, and names the
// behavior invariant it protects. The matrix in
// docs/contributing/historical-execution-regressions.md maps each interaction (including the
// package-local watch/cache tests) to these names.
//
// Boundaries:
//   - The "promote" command does not exist yet; TestPromotionDeliveryCrossFeature
//     exercises the existing branch-retarget and durable delivery promotion
//     primitives that the future command will call.
//   - Backfill metadata scaling and persistent-state ownership are covered
//     elsewhere and are intentionally not duplicated here.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	cachepkg "sandman/internal/cache"
	datumplan "sandman/internal/datum"
	"sandman/internal/execution"
	"sandman/internal/store"
	"sandman/internal/worker"
)

// TestReplayPipelineUpdateCrossFeature is combination 1
// (replay x pipeline update) and the permanent replay-pipeline-update reproduction: replay of
// a historical job stays reproducible at its recorded pipeline version
// after later versions overwrite the live pipeline record and dedup table.
func TestReplayPipelineUpdateCrossFeature(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "same-input"})
	writeVersion := func(v string) *client.Transform {
		return &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", fmt.Sprintf(`printf %s > "${OUT}/out.txt"`, v)},
		}
	}
	p := client.Pipeline{
		Name:      "ta-replay-update",
		Transform: writeVersion("v1"),
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateSuccess {
		t.Fatalf("original v1 job = %s (%s), want success", orig.State, orig.Reason)
	}
	if got, err := st.GetFile(orig.OutputCommit, "out.txt"); err != nil || string(got) != "v1" {
		t.Fatalf("original v1 output = %q, %v; want v1", got, err)
	}

	for i, v := range []string{"v2", "v3"} {
		pNext := p
		pNext.Update = true
		pNext.Reprocess = true
		pNext.Transform = writeVersion(v)
		rpSavePipeline(t, d, pNext, i+2)
		started, err := d.runPipeline(p.Name, []string{cm.ID}, "")
		if err != nil {
			t.Fatalf("run %s: %v", v, err)
		}
		fin := rpWaitTerminal(t, d, started.ID)
		if fin.State != stateSuccess {
			t.Fatalf("%s job = %s (%s), want success", v, fin.State, fin.Reason)
		}
		if got, err := st.GetFile(fin.OutputCommit, "out.txt"); err != nil || string(got) != v {
			t.Fatalf("%s output = %q, %v; want %s", v, got, err, v)
		}
	}

	// The update job's terminal record is persisted before settlement's
	// deferred cleanup and best-effort dedup write; wait for the job
	// goroutine to finish before snapshotting the live dedup table.
	waitForJobCleanup(t, d, "v3 job cleanup did not finish before live dedup snapshot", func() bool {
		return d.countRunningJobs() == 0
	})
	liveHead := st.HeadCommit(p.Name, "master")
	liveDedupPath := d.dedupPath(p.Name)
	liveDedupBefore, err := os.ReadFile(liveDedupPath)
	if err != nil {
		t.Fatalf("read live dedup: %v", err)
	}

	res, err := d.replayJob(orig.ID, false)
	if err != nil {
		t.Fatalf("replay v1: %v", err)
	}
	if res.PipelineVersion != 1 || res.Executed != 1 || res.Carried != 0 {
		t.Fatalf("replay v1 result = %+v, want version 1 executed 1 carried 0", res)
	}
	if res.Identity == nil || res.Identity.PipelineVersion != 1 {
		t.Fatalf("replay v1 identity = %+v, want pipeline version 1", res.Identity)
	}
	replayed := rpWaitTerminal(t, d, res.JobID)
	if replayed.State != stateSuccess {
		t.Fatalf("replayed v1 job = %s (%s)", replayed.State, replayed.Reason)
	}
	if got, err := st.GetFile(replayed.OutputCommit, "out.txt"); err != nil || string(got) != "v1" {
		t.Fatalf("replayed v1 output = %q, %v; want v1 (not newer live version)", got, err)
	}
	if replayed.Version != 1 || replayed.Manifest == nil || replayed.Manifest.PipelineVersion != 1 {
		t.Fatalf("replayed job version/manifest = v%d manifest=%+v, want v1", replayed.Version, replayed.Manifest)
	}
	if got := st.HeadCommit(p.Name, "master"); got != liveHead {
		t.Fatalf("replay moved live output branch head: %s -> %s", liveHead, got)
	}
	liveDedupAfter, err := os.ReadFile(liveDedupPath)
	if err != nil {
		t.Fatalf("read live dedup after replay: %v", err)
	}
	if !bytes.Equal(liveDedupBefore, liveDedupAfter) {
		t.Fatalf("replay modified live pipeline dedup table")
	}
}

// TestReplayDedupPreservesHistoricalOutputsCrossFeature is
// combination 2 (replay x dedup) and the permanent replay-dedup reproduction: current
// pipeline outputs cannot replace historical ones. A failed-only replay
// carries only the original job's immutable success blob and executes only
// the original failure under the original transform, while live dedup stays
// untouched.
func TestReplayDedupPreservesHistoricalOutputsCrossFeature(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A", "b.txt": "B"})
	v1Script := `if [ -f "${in}/b.txt" ] && [ ! -f "$HOME/ok" ]; then exit 1; fi; if [ -f "${in}/a.txt" ]; then printf V1A > "${OUT}/a.txt"; else printf V1B > "${OUT}/b.txt"; fi`
	v2Script := `if [ -f "${in}/a.txt" ]; then printf V2A > "${OUT}/a.txt"; else printf V2B > "${OUT}/b.txt"; fi`
	p := client.Pipeline{
		Name:      "ta-replay-dedup",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", v1Script}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateFailure {
		t.Fatalf("original job = %s (%s), want failure", orig.State, orig.Reason)
	}
	if orig.DatumStates["a.txt"] != stateSuccess || orig.DatumStates["b.txt"] != stateFailed {
		t.Fatalf("original datum states = %v", orig.DatumStates)
	}
	origAResult := orig.DatumResults["a.txt"]
	if len(origAResult.Files) == 0 {
		t.Fatalf("original a.txt result has no immutable output files: %+v", origAResult)
	}
	origAHash := origAResult.Files[0].Hash

	p2 := p
	p2.Update = true
	p2.Reprocess = true
	p2.Transform = &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", v2Script}}
	rpSavePipeline(t, d, p2, 2)
	started, err := d.runPipeline(p.Name, []string{cm.ID}, "")
	if err != nil {
		t.Fatalf("run v2: %v", err)
	}
	v2Job := rpWaitTerminal(t, d, started.ID)
	if v2Job.State != stateSuccess {
		t.Fatalf("v2 job = %s (%s), want success", v2Job.State, v2Job.Reason)
	}
	if got, err := st.GetFile(v2Job.OutputCommit, "a.txt"); err != nil || string(got) != "V2A" {
		t.Fatalf("v2 output a.txt = %q, %v; want V2A", got, err)
	}
	waitForJobCleanup(t, d, "v2 job cleanup did not finish before live dedup snapshot", func() bool {
		return d.countRunningJobs() == 0
	})
	liveDedupBefore, err := os.ReadFile(d.dedupPath(p.Name))
	if err != nil {
		t.Fatalf("read live dedup: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "ok"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := d.replayJob(orig.ID, true)
	if err != nil {
		t.Fatalf("failed-only replay: %v", err)
	}
	if res.Replayed != 1 || res.Skipped != 1 || res.Unreplayable != 0 || res.Executed != 1 || res.Carried != 1 {
		t.Fatalf("failed-only replay counts = %+v, want replay/execute 1 skip/carry 1", res)
	}
	if len(res.CarriedOutputs) != 1 {
		t.Fatalf("carried outputs = %+v, want 1", res.CarriedOutputs)
	}
	carried := res.CarriedOutputs[0]
	if carried.DatumID != "a.txt" || carried.OriginalJobID != orig.ID ||
		carried.OriginalOutputCommit != orig.OutputCommit || !carried.Verified ||
		len(carried.Files) == 0 || carried.Files[0].Hash != origAHash {
		t.Fatalf("carried output evidence = %+v, want original a.txt blob %s", carried, origAHash)
	}
	replayed := rpWaitTerminal(t, d, res.JobID)
	if replayed.State != stateSuccess {
		t.Fatalf("failed-only replay job = %s (%s)", replayed.State, replayed.Reason)
	}
	if got, err := st.GetFile(replayed.OutputCommit, "a.txt"); err != nil || string(got) != "V1A" {
		t.Fatalf("replayed a.txt = %q, %v; want original immutable V1A (not current V2A)", got, err)
	}
	if got, err := st.GetFile(replayed.OutputCommit, "b.txt"); err != nil || string(got) != "V1B" {
		t.Fatalf("replayed b.txt = %q, %v; want V1B executed by original v1", got, err)
	}
	aResult := replayed.DatumResults["a.txt"]
	if aResult.Outcome != stateSkipped || aResult.CarriedFromJob != orig.ID || aResult.CarriedFromOutputCommit != orig.OutputCommit {
		t.Fatalf("replayed a.txt provenance = %+v", aResult)
	}
	for _, id := range []string{"a.txt", "b.txt"} {
		if got, err := st.GetFile(replayed.OutputCommit, id); err == nil && strings.HasPrefix(string(got), "V2") {
			t.Fatalf("replayed %s adopted current pipeline output %q", id, got)
		}
	}
	liveDedupAfter, err := os.ReadFile(d.dedupPath(p.Name))
	if err != nil {
		t.Fatalf("read live dedup after replay: %v", err)
	}
	if !bytes.Equal(liveDedupBefore, liveDedupAfter) {
		t.Fatalf("failed-only replay modified live pipeline dedup table")
	}
}

// TestBackfillEgressIsolationCrossFeature is combination 3
// (backfill x egress) and the permanent backfill-egress reproduction: a historical
// backfill never reads, clears, or writes the live external egress
// destination.
func TestBackfillEgressIsolationCrossFeature(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})
	egressDir := t.TempDir()
	p := client.Pipeline{
		Name: "ta-egress-pipe",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cat "${src}/f.txt" > "${OUT}/out.txt"`},
		},
		Input:  &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		Egress: &client.Egress{URL: "file://" + egressDir},
	}
	rpSavePipeline(t, d, p, 1)
	live := rpTriggerAndWait(t, d, p.Name, c2)
	if live.State != stateSuccess {
		t.Fatalf("live job = %s (%s), want success", live.State, live.Reason)
	}
	if got, err := os.ReadFile(filepath.Join(egressDir, "out.txt")); err != nil || string(got) != "two" {
		t.Fatalf("live egress out.txt = %q, %v; want two", got, err)
	}
	if err := os.WriteFile(filepath.Join(egressDir, "sentinel.txt"), []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForJobCleanup(t, d, "live job cleanup did not finish before dedup snapshot", func() bool {
		return d.countRunningJobs() == 0
	})
	egressBefore := histReadDirSnapshot(t, egressDir)
	liveHead := st.HeadCommit(p.Name, "master")
	liveDedupBefore, err := os.ReadFile(d.dedupPath(p.Name))
	if err != nil {
		t.Fatalf("read live dedup: %v", err)
	}

	c := bfServer(t, d)
	rec, err := c.CreateBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("create backfill: %v", err)
	}
	if rec.SideEffects == nil || !rec.SideEffects.Historical || rec.SideEffects.EgressEnabled {
		t.Fatalf("backfill side-effect policy = %+v, want historical without egress", rec.SideEffects)
	}
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || len(final.Items) != 1 || final.Items[0].OutputCommit == "" {
		t.Fatalf("backfill final = %+v", final)
	}
	if got, err := st.GetFile(final.Items[0].OutputCommit, "out.txt"); err != nil || string(got) != "one" {
		t.Fatalf("backfill isolated output = %q, %v; want one", got, err)
	}
	if got := st.HeadCommit(p.Name, "master"); got != liveHead {
		t.Fatalf("backfill moved live output branch head: %s -> %s", liveHead, got)
	}
	egressAfter := histReadDirSnapshot(t, egressDir)
	if !reflect.DeepEqual(egressAfter, egressBefore) {
		t.Fatalf("backfill changed live egress destination:\nbefore=%v\nafter=%v", egressBefore, egressAfter)
	}
	liveDedupAfter, err := os.ReadFile(d.dedupPath(p.Name))
	if err != nil {
		t.Fatalf("read live dedup after backfill: %v", err)
	}
	if !bytes.Equal(liveDedupBefore, liveDedupAfter) {
		t.Fatalf("backfill modified live pipeline dedup table")
	}
}

// TestBackfillCrossJoinInputResolutionCrossFeature is
// combination 4 (backfill x cross/join) and the permanent backfill-cross-join reproduction:
// every required input side is resolved (processing the expected datum set)
// or the request is explicitly rejected; an unresolved side never becomes a
// zero-datum success.
func TestBackfillCrossJoinInputResolutionCrossFeature(t *testing.T) {
	t.Run("cross original resolves all sides and expected product", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		for _, repo := range []string{"src", "side"} {
			if err := st.CreateRepo(repo); err != nil {
				t.Fatal(err)
			}
		}
		bfCreatePipe(t, d, client.Pipeline{
			Name:      "ta-cross",
			Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Cross: []client.Input{
				{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
				{Name: "side", Repo: "side", Branch: "master", Glob: "/*"},
			}},
			OutputBranch: "master",
		})
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a1.txt": "A1", "a2.txt": "A2"})
		s1 := ibCommit(t, st, "side", "master", map[string]string{"b1.txt": "B1", "b2.txt": "B2"})
		bfSeedHistoricalJob(t, d, "ta-cross", map[string]client.Commit{"src@master": c1, "side@master": s1})

		rec, err := d.startBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		})
		if err != nil {
			t.Fatalf("startBackfill: %v", err)
		}
		if len(rec.Items) != 1 || len(rec.Items[0].InputBindings) != 2 {
			t.Fatalf("accepted cross item not fully bound: %+v", rec.Items)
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
			t.Fatalf("cross job = %s processed=%d failed=%d, want success with 4 expected datums", jr.State, jr.Processed, jr.Failed)
		}
		if len(jr.InputBindings) != 2 || jr.InputBindings[0].Commit != c1.ID || jr.InputBindings[1].Commit != s1.ID {
			t.Fatalf("cross job bindings = %+v", jr.InputBindings)
		}
	})

	t.Run("join missing side explicitly rejected with no zero-datum job", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		for _, repo := range []string{"src", "side"} {
			if err := st.CreateRepo(repo); err != nil {
				t.Fatal(err)
			}
		}
		bfCreatePipe(t, d, client.Pipeline{
			Name:      "ta-join",
			Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Join: []client.Input{
				{Name: "a", Repo: "src", Branch: "master", Glob: "/(*)", JoinOn: "$1"},
				{Name: "b", Repo: "side", Branch: "master", Glob: "/(*)", JoinOn: "$1"},
			}},
			OutputBranch: "master",
		})
		c1 := ibCommit(t, st, "src", "master", map[string]string{"k1": "1", "k2": "2", "k3": "3"})
		s1 := ibCommit(t, st, "side", "master", map[string]string{"k2": "2", "k3": "3", "k4": "4"})

		if _, err := d.startBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		}); err == nil || !strings.Contains(err.Error(), "no historical job") {
			t.Fatalf("original join without history error = %v, want explicit rejection", err)
		}
		if _, err := d.startBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
			InputPolicy: client.BackfillInputPolicyExplicit,
		}); err == nil || !strings.Contains(err.Error(), "explicit") {
			t.Fatalf("explicit join missing side error = %v, want explicit rejection", err)
		}
		if got := len(bfWaitRecords(d)); got != 0 {
			t.Fatalf("rejected join backfills persisted %d record(s)", got)
		}
		if jobs := d.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("rejected join backfill created jobs: %+v", jobs)
		}

		rec, err := d.startBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
			InputPolicy:   client.BackfillInputPolicyExplicit,
			InputBindings: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: s1.ID}},
		})
		if err != nil {
			t.Fatalf("explicit join startBackfill: %v", err)
		}
		c := bfServer(t, d)
		final := waitBackfill(t, c, rec.ID, nil)
		if final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 {
			t.Fatalf("explicit join final = %+v", final)
		}
		jr, err := d.loadJobRec(final.Items[0].JobID)
		if err != nil {
			t.Fatal(err)
		}
		if jr.State != stateSuccess || jr.Processed != 2 {
			t.Fatalf("join job = %s processed=%d, want success with 2 matching datums", jr.State, jr.Processed)
		}
	})
}

// TestBackfillBackupRestoreProgressCrossFeature is combination
// 5 (backfill x backup) and the permanent backfill-backup-restore reproduction: restore retains
// execution progress for active, completed, and cancelled backfills.
func TestBackfillBackupRestoreProgressCrossFeature(t *testing.T) {
	d := maNewDaemon(t)
	active := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "ta-bf-active",
		State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: "rev-active", Branch: "master",
			DestinationBranch: "backfill", State: client.BackfillItemRunning,
			JobID: "ta-bf-job-active", Provenance: []string{"rev-active"},
		}},
		Warnings: []string{},
	}
	completed := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "ta-bf-done",
		State: client.BackfillStateSucceeded, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(), FinishedAt: now(),
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: "rev-done", Branch: "master",
			DestinationBranch: "backfill", State: client.BackfillItemSuccess,
			JobID: "ta-bf-job-done", OutputCommit: "ta-output-done",
			Provenance: []string{"rev-done", "ta-output-done"},
		}},
		Warnings: []string{},
	}
	cancelled := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "ta-bf-cancelled",
		State: client.BackfillStateCancelled, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(), FinishedAt: now(), CancelRequested: true,
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: "rev-cancel", Branch: "master",
			DestinationBranch: "backfill", State: client.BackfillItemSkipped,
			Reason: "cancelled before dispatch", Provenance: []string{"rev-cancel"},
		}},
		Warnings: []string{},
	}
	want := []*client.BackfillRecord{&active, &completed, &cancelled}
	for _, rec := range want {
		if err := d.saveBackfill(rec); err != nil {
			t.Fatalf("save backfill %s: %v", rec.ID, err)
		}
	}

	out := httptest.NewRecorder()
	if err := d.backupH(out, httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := out.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	files := backupFilesForTest(t, archive)
	for _, rec := range want {
		if _, ok := files["backfills/"+rec.ID+".json"]; !ok {
			t.Fatalf("backup archive missing backfill %s", rec.ID)
		}
	}

	restoreDir := t.TempDir()
	extractBackupForTest(t, restoreDir, archive)
	restored := &daemon{state: restoreDir, name: "ta-restored", store: store.New(restoreDir), running: map[string]*runningJob{}}
	for _, rec := range want {
		got, err := restored.loadBackfill(rec.ID)
		if err != nil {
			t.Fatalf("restored loadBackfill %s: %v", rec.ID, err)
		}
		if got.State != rec.State || got.CancelRequested != rec.CancelRequested {
			t.Fatalf("restored %s state = %q cancel=%v, want %q cancel=%v", rec.ID, got.State, got.CancelRequested, rec.State, rec.CancelRequested)
		}
		if !reflect.DeepEqual(got.Progress, rec.Progress) {
			t.Fatalf("restored %s progress = %+v, want %+v", rec.ID, got.Progress, rec.Progress)
		}
		if !reflect.DeepEqual(got.Items, rec.Items) {
			t.Fatalf("restored %s items = %+v, want %+v", rec.ID, got.Items, rec.Items)
		}
	}
	list, err := restored.listBackfills()
	if err != nil {
		t.Fatalf("list restored backfills: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("restored backfill count = %d, want 3", len(list))
	}
}

// TestBackfillCancelRestartIdempotentCrossFeature is
// combination 6 (backfill x cancellation x restart) and the permanent
// reproduction: cancellation always terminates, and repeated restart /
// reconcile cycles stay terminal and never duplicate work.
func TestBackfillCancelRestartIdempotentCrossFeature(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	runner := &bfGateRunner{}
	d.runner = runner
	bfCreatePipe(t, d, client.Pipeline{
		Name:         "ta-bf-cancel",
		Transform:    &client.Transform{Image: "alpine", Cmd: []string{"true"}},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})

	c := bfServer(t, d)
	rec, err := c.CreateBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c2.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("CreateBackfill: %v", err)
	}
	waitBF(t, func() bool { _, _, total := runner.snapshot(); return total == 1 }, "first backfill item started")

	if _, err := c.CancelBackfill(rec.ID); err != nil {
		t.Fatalf("CancelBackfill: %v", err)
	}
	mid := waitBackfill(t, c, rec.ID, func(r client.BackfillRecord) bool {
		return r.State == client.BackfillStateCancelling
	})
	if mid.Progress.Running != 1 || mid.Progress.Pending != 0 {
		t.Fatalf("mid-cancel progress = %+v, want 1 running and 0 pending", mid.Progress)
	}
	runner.releaseAll()
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateCancelled {
		t.Fatalf("final backfill state = %s, want cancelled: %+v", final.State, final)
	}
	if final.Progress.Running != 0 {
		t.Fatalf("cancelled backfill still reports running items: %+v", final.Progress)
	}
	if sum := final.Progress.Success + final.Progress.Failure + final.Progress.Killed + final.Progress.Skipped; sum != final.Progress.Total {
		t.Fatalf("cancelled progress not convergent: %+v", final.Progress)
	}

	jobsBefore := len(bfJobsForPipeline(d, "ta-bf-cancel"))
	if jobsBefore != 1 {
		t.Fatalf("jobs before restarts = %d, want 1: %+v", jobsBefore, bfJobsForPipeline(d, "ta-bf-cancel"))
	}
	for i := range 3 {
		d2 := &daemon{state: d.state, name: d.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
		d2.resumeBackfills()
		got, err := d2.inspectBackfill(rec.ID)
		if err != nil {
			t.Fatalf("restart %d inspect: %v", i, err)
		}
		if got.State != client.BackfillStateCancelled || got.Progress.Running != 0 {
			t.Fatalf("restart %d backfill = %+v, want terminal cancelled with no running work", i, got)
		}
		if jobs := bfJobsForPipeline(d2, "ta-bf-cancel"); len(jobs) != jobsBefore {
			t.Fatalf("restart %d changed job count: %d -> %d", i, jobsBefore, len(jobs))
		}
	}
}

// TestBackfillFrozenVersionCrossFeature covers frozen execution identity:
// an accepted backfill runs its frozen pipeline version,
// spec commit, transform, and bindings even after the pipeline is updated
// and the daemon restarts before dispatch.
func TestBackfillFrozenVersionCrossFeature(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	p := client.Pipeline{
		Name: "ta-bf-frozen",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf v1 > "${OUT}/out.txt"`},
		},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	}
	bfCreatePipe(t, d, p)
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "2"})
	req := client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c2.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	}
	plan, err := backfill.BuildPlan(daemonBackfillClient{d: d}, backfillRequestFromClient(req))
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	if err := validateBackfillPlanFrozen(plan); err != nil {
		t.Fatalf("validate frozen backfill plan: %v", err)
	}
	rec := buildBackfillRecordFromPlan(plan, "ta-bf-frozen-record", now())
	if err := d.saveBackfill(rec); err != nil {
		t.Fatal(err)
	}
	v1, err := d.loadPipeline("ta-bf-frozen")
	if err != nil {
		t.Fatal(err)
	}

	updater := &daemon{state: d.state, name: "ta-updater", store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
	existing, err := updater.loadPipeline("ta-bf-frozen")
	if err != nil {
		t.Fatal(err)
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
		t.Fatalf("pipeline update = v%d spec %q, want v2 with new spec", updated.Version, updated.SpecCommit)
	}

	restarted := &daemon{state: d.state, name: "ta-restarted", store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
	restarted.resumeBackfills()
	c := bfServer(t, restarted)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 2 {
		t.Fatalf("restarted backfill final = %+v", final)
	}
	for i, it := range final.Items {
		jr, err := restarted.loadJobRec(it.JobID)
		if err != nil {
			t.Fatal(err)
		}
		if jr.Version != 1 || jr.SpecCommit != v1.SpecCommit || jr.Image != "alpine:3.21" {
			t.Fatalf("item %d job = v%d spec %q image %q, want frozen v1 %q alpine:3.21",
				i, jr.Version, jr.SpecCommit, jr.Image, v1.SpecCommit)
		}
		if jr.Transform == nil || !strings.Contains(strings.Join(jr.Transform.Cmd, " "), "v1") {
			t.Fatalf("item %d job transform = %+v, want frozen v1", i, jr.Transform)
		}
	}
	if got, err := st.GetFile(st.HeadCommit("ta-bf-frozen", "backfill"), "out.txt"); err != nil || string(got) != "v1" {
		t.Fatalf("backfill destination output = %q, %v; want frozen v1", got, err)
	}
}

// TestRetentionReplayCrossFeature is combination 8 (retention x
// replay): retention prunes job scratch but preserves the job record,
// manifest, and commit-referenced output evidence a replay depends on; the
// replay then remains reproducible (or would report explicit unreplayable
// evidence, never fabricate). See also the explicit-unavailability assertion
// in TestGCManifestsEvidenceRetentionCrossFeature.
func TestRetentionReplayCrossFeature(t *testing.T) {
	d, st := newHistoricalReproDaemon(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A", "b.txt": "B"})
	script := `if [ -f "${in}/b.txt" ] && [ ! -f "$HOME/ok" ]; then exit 1; fi; if [ -f "${in}/a.txt" ]; then printf V1A > "${OUT}/a.txt"; else printf V1B > "${OUT}/b.txt"; fi`
	p := client.Pipeline{
		Name:      "ta-retention-replay",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", script}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateFailure {
		t.Fatalf("original job = %s (%s), want failure", orig.State, orig.Reason)
	}
	if orig.Manifest == nil || orig.Manifest.ID == "" || len(orig.Manifest.DatumResults) != 2 {
		t.Fatalf("original manifest missing evidence: %+v", orig.Manifest)
	}
	origManifestID := orig.Manifest.ID
	origAHash := orig.DatumResults["a.txt"].Files[0].Hash

	rec, err := d.loadJobRec(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Finished = time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	d.jobRetention = time.Hour
	d.jobViewRetention = time.Hour
	apply, err := d.applyRetention(true, time.Now().UTC())
	if err != nil {
		t.Fatalf("applyRetention: %v", err)
	}
	if len(apply.Errors) != 0 {
		t.Fatalf("retention apply errors = %v", apply.Errors)
	}

	after, err := d.loadJobRec(orig.ID)
	if err != nil {
		t.Fatalf("load job after retention: %v", err)
	}
	if after.Manifest == nil || after.Manifest.ID != origManifestID {
		t.Fatalf("retention changed/lost manifest: before=%s after=%+v", origManifestID, after.Manifest)
	}
	if got := after.DatumResults["a.txt"].Files[0].Hash; got != origAHash {
		t.Fatalf("retention changed datum output evidence: %q want %q", got, origAHash)
	}
	if got, err := st.GetFile(orig.OutputCommit, "a.txt"); err != nil || string(got) != "V1A" {
		t.Fatalf("retention removed output evidence from store: %q, %v", got, err)
	}
	if m, err := d.manifestForJob(after); err != nil || m.ID != origManifestID {
		t.Fatalf("manifest lookup after retention = %+v, %v; want %s", m, err, origManifestID)
	}

	if err := os.WriteFile(filepath.Join(home, "ok"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := d.replayJob(orig.ID, true)
	if err != nil {
		t.Fatalf("failed-only replay after retention: %v", err)
	}
	if res.Carried != 1 || res.Executed != 1 || res.Unreplayable != 0 {
		t.Fatalf("replay after retention = %+v, want carried 1 executed 1 unreplayable 0", res)
	}
	replayed := rpWaitTerminal(t, d, res.JobID)
	if replayed.State != stateSuccess {
		t.Fatalf("replayed job = %s (%s)", replayed.State, replayed.Reason)
	}
	if got, err := st.GetFile(replayed.OutputCommit, "a.txt"); err != nil || string(got) != "V1A" {
		t.Fatalf("replayed carried a.txt = %q, %v; want V1A", got, err)
	}
	if got, err := st.GetFile(replayed.OutputCommit, "b.txt"); err != nil || string(got) != "V1B" {
		t.Fatalf("replayed executed b.txt = %q, %v; want V1B", got, err)
	}
	if replayed.Manifest == nil || replayed.Manifest.ID == "" {
		t.Fatalf("replayed job manifest missing after retention/replay: %+v", replayed.Manifest)
	}
}

// TestProjectApplyLostResponseCrossFeature is combination 7
// (project apply x lost response) and the permanent project-apply-lost-response reproduction: after
// the server finishes a deployment whose response was lost, the deployment
// stays coherent and a same-key retry discovers the finished outcome without
// duplicating repositories or pipeline versions.
func TestProjectApplyLostResponseCrossFeature(t *testing.T) {
	d := newTxParityDaemon(t)
	ts := httptest.NewServer(d.apiHandler())
	defer ts.Close()
	c := client.New(strings.TrimPrefix(ts.URL, "http://"))

	req := client.DeploymentRequest{
		IdempotencyKey: "ta-lost-response-key",
		RequestHash:    "ta-lost-response-hash",
		Project:        "ml-demo",
		Repos:          []string{"ta-raw-data"},
	}
	start, err := c.StartDeployment(req)
	if err != nil {
		t.Fatalf("StartDeployment: %v", err)
	}
	if start.Status != client.DeploymentStatusOpen || start.ID == "" {
		t.Fatalf("start outcome = %+v", start)
	}
	spec := client.Pipeline{
		Name:      "ta-train",
		Transform: txParityTransform(),
		Input:     &client.Input{Name: "raw", Repo: "ta-raw-data", Glob: "/*"},
	}
	if err := c.CreatePipelineTx(spec, start.ID); err != nil {
		t.Fatalf("stage pipeline: %v", err)
	}

	// Finish the deployment but discard the response: the client never sees
	// the outcome even though the server committed it.
	resp, err := http.Post(ts.URL+"/api/v1/transactions/"+start.ID+"/finish", "application/json", nil)
	if err != nil {
		t.Fatalf("finish request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("finish status = %d, want 200", resp.StatusCode)
	}

	// Same-key retry discovers the finished outcome; it does not deploy a
	// second revision.
	retry, err := c.StartDeployment(req)
	if err != nil {
		t.Fatalf("same-key retry StartDeployment: %v", err)
	}
	if !retry.Idempotent || retry.ID != start.ID || retry.Status != client.DeploymentStatusFinished {
		t.Fatalf("same-key retry = %+v, want idempotent finished %s", retry, start.ID)
	}
	outcome, err := c.GetDeployment(req.IdempotencyKey)
	if err != nil {
		t.Fatalf("GetDeployment: %v", err)
	}
	if outcome.ID != start.ID || outcome.Status != client.DeploymentStatusFinished || len(outcome.Ops) != 1 {
		t.Fatalf("deployment outcome = %+v", outcome)
	}
	if outcome.Ops[0].Pipeline != "ta-train" || outcome.Ops[0].Version != 1 {
		t.Fatalf("deployment op = %+v, want ta-train v1", outcome.Ops[0])
	}
	again, err := c.FinishDeployment(start.ID)
	if err != nil {
		t.Fatalf("duplicate finish: %v", err)
	}
	if !again.Idempotent || again.ID != start.ID || again.Status != client.DeploymentStatusFinished {
		t.Fatalf("duplicate finish = %+v", again)
	}
	if _, err := c.InspectRepo("ta-raw-data"); err != nil {
		t.Fatalf("required repo missing after lost-response retry: %v", err)
	}
	if _, err := c.InspectRepo("ta-train"); err != nil {
		t.Fatalf("output repo missing after lost-response retry: %v", err)
	}
	pi, err := c.InspectPipeline("ta-train")
	if err != nil || pi.Version != 1 {
		t.Fatalf("pipeline after lost-response retry = %+v (err %v), want v1", pi, err)
	}
	if _, err := c.InspectTransaction(start.ID); err == nil {
		t.Fatal("finished deployment remained in open transaction list")
	}
}

// TestPromotionDeliveryCrossFeature is combination 11 (branch
// promotion x downstream delivery): retargeting/promoting a finished
// revision processes exactly that intended revision once. The user-facing
// promote command is future work; this test pins the existing branch
// retarget and durable delivery promotion (suppressed -> notify) primitives
// it will call.
func TestPromotionDeliveryCrossFeature(t *testing.T) {
	t.Run("branch retarget processes finished revision once", func(t *testing.T) {
		d, st, _ := newPublicationTestDaemon(t)
		d.runner = &processRunner{}
		newPublicationTestRepo(t, st, "ta-promo")
		_ = commitTestRevision(t, st, "ta-promo", "master", map[string]string{"f.txt": "base"})
		target := commitTestRevision(t, st, "ta-promo", "staging", map[string]string{"f.txt": "target"})
		saveDeliveryWatcher(t, d, "ta-promo-down", "ta-promo", "master")

		if err := d.createBranch("ta-promo", "master", target.ID); err != nil {
			t.Fatalf("retarget to finished commit: %v", err)
		}
		job := waitPublicationJob(t, d, "ta-promo-down")
		if job.State != stateSuccess {
			t.Fatalf("downstream job = %s (%s), want success", job.State, job.Reason)
		}
		jrec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !containsEntry(jrec.InputCommits, target.ID) {
			t.Fatalf("downstream job inputs = %v, want intended revision %s", jrec.InputCommits, target.ID)
		}
		if got, err := st.GetFile(jrec.OutputCommit, "out.txt"); err != nil || string(got) != "target" {
			t.Fatalf("downstream output = %q, %v; want target", got, err)
		}
		key := publicationKey("ta-promo", "master", target.ID)
		delivery, ok := d.loadCommitDelivery(key)
		if !ok || delivery.State != deliveryDelivered {
			t.Fatalf("delivery record = %+v (found %t), want delivered", delivery, ok)
		}
		if sub, ok := delivery.Subscriber("ta-promo-down"); !ok || sub.State != subscriberDelivered || sub.JobID != job.ID {
			t.Fatalf("subscriber ledger = %+v (found %t), want delivered job %s", sub, ok, job.ID)
		}

		// Promoting the same revision onto the same branch again is
		// idempotent: one delivery, one job.
		if err := d.createBranch("ta-promo", "master", target.ID); err != nil {
			t.Fatalf("repeat retarget: %v", err)
		}
		waitTerminalDeliveries(t, d)
		if jobs := d.mustListJobs(); len(jobs) != 1 {
			t.Fatalf("repeat retarget produced %d jobs, want 1: %+v", len(jobs), jobs)
		}
	})

	t.Run("suppressed delivery promotion processes revision once", func(t *testing.T) {
		d, st, _ := newPublicationTestDaemon(t)
		d.runner = &processRunner{}
		newPublicationTestRepo(t, st, "ta-promo-src")
		saveDeliveryWatcher(t, d, "ta-promo-sup", "ta-promo-src", "master")

		cm, err := d.publishCommit(&commitPublication{
			Repo:   "ta-promo-src",
			Branch: "master",
			Notify: false,
			Write: func(id string) error {
				return st.OverwriteFile(id, "f.txt", []byte("promoted"))
			},
		})
		if err != nil {
			t.Fatalf("suppressed publication: %v", err)
		}
		key := publicationKey("ta-promo-src", "master", cm.ID)
		rec, ok := d.loadCommitDelivery(key)
		if !ok || rec.State != deliverySuppressed || rec.Notify {
			t.Fatalf("initial delivery = %+v (found %t), want suppressed", rec, ok)
		}
		if jobs := d.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("suppressed delivery fired downstream early: %+v", jobs)
		}

		d.notifyCommit(cm)
		job := waitPublicationJob(t, d, "ta-promo-sup")
		if job.State != stateSuccess {
			t.Fatalf("promoted downstream job = %s (%s), want success", job.State, job.Reason)
		}
		jrec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !containsEntry(jrec.InputCommits, cm.ID) {
			t.Fatalf("promoted job inputs = %v, want %s", jrec.InputCommits, cm.ID)
		}
		if got, err := st.GetFile(jrec.OutputCommit, "out.txt"); err != nil || string(got) != "promoted" {
			t.Fatalf("promoted output = %q, %v; want promoted", got, err)
		}
		d.notifyCommit(cm)
		waitTerminalDeliveries(t, d)
		if jobs := d.mustListJobs(); len(jobs) != 1 {
			t.Fatalf("repeated promotion produced %d jobs, want 1: %+v", len(jobs), jobs)
		}
		rec, ok = d.loadCommitDelivery(key)
		if !ok || rec.State != deliveryDelivered {
			t.Fatalf("promoted delivery = %+v (found %t), want delivered", rec, ok)
		}
		if sub, ok := rec.Subscriber("ta-promo-sup"); !ok || sub.State != subscriberDelivered || sub.JobID != job.ID {
			t.Fatalf("promoted subscriber ledger = %+v (found %t), want delivered job %s", sub, ok, job.ID)
		}
	})
}

// newHistoricalReproDaemon is a daemon whose store lives at the canonical
// <state>/repos location (matching production and the retention/GC
// reference scanner) with an immutable image digest for replay identity.
func newHistoricalReproDaemon(t *testing.T) (*daemon, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{
		state:   dir,
		name:    "ta-repro",
		store:   st,
		runner:  &reproRunner{processRunner: &processRunner{}, digest: reproDigest},
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return d, st
}

// saveDeliveryWatcher installs a running pipeline that copies one input
// file into its own output, so retarget/promotion tests can assert the
// intended revision was actually processed.
func saveDeliveryWatcher(t *testing.T, d *daemon, name, repo, branch string) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name: name,
			Transform: &client.Transform{
				Image: "alpine",
				Cmd:   []string{"sh", "-c", `cp "${in}/f.txt" "${OUT}/out.txt"`},
			},
			Input:        &client.Input{Name: "in", Repo: repo, Branch: branch, Glob: "/*"},
			OutputBranch: "master",
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save delivery watcher %s: %v", name, err)
	}
}

// TestGCManifestsEvidenceRetentionCrossFeature is combination 12
// (GC x manifests): referenced execution evidence and manifests survive
// collection/retention, while unavailable evidence is reported explicitly
// rather than served stale or silently.
func TestGCManifestsEvidenceRetentionCrossFeature(t *testing.T) {
	d, st := newHistoricalReproDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	p := client.Pipeline{
		Name: "ta-gc-manifest",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cp "${src}/a.txt" "${OUT}/out.txt"`},
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	cm := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "evidence"})
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateSuccess {
		t.Fatalf("job = %s (%s), want success", orig.State, orig.Reason)
	}
	// Terminal job.json is persisted before settlement's deferred cleanup
	// unregisters the running handle. An active handle makes Apply skip blob
	// GC (and correctly protects scratch), so wait for cleanup before
	// asserting that the unreferenced object is collected.
	waitForJobCleanup(t, d, "original job cleanup before GC retention test", func() bool {
		return d.countRunningJobs() == 0
	})
	if orig.Manifest == nil || orig.Manifest.ID == "" || len(orig.Manifest.DatumResults) == 0 {
		t.Fatalf("job manifest missing datum evidence: %+v", orig.Manifest)
	}
	manifestID := orig.Manifest.ID
	dr := orig.Manifest.DatumResults[0]
	if dr.OutputCommit != orig.OutputCommit || len(dr.OutputFiles) == 0 || dr.OutputFiles[0].Hash == "" {
		t.Fatalf("manifest datum result = %+v, want output evidence on %s", dr, orig.OutputCommit)
	}
	evidenceHash := dr.OutputFiles[0].Hash
	evidenceBlob := st.ObjectPath(evidenceHash)
	if _, err := os.Stat(evidenceBlob); err != nil {
		t.Fatalf("manifest-referenced evidence blob missing before GC: %v", err)
	}

	// Declare an explicit artifact as additional durable execution evidence.
	maWriteFile(t, filepath.Join(d.jobDir(orig.ID), "out", "artifact.txt"), []byte("artifact-evidence"))
	rec, err := d.loadJobRec(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	art, err := d.declareJobArtifacts(rec, client.ArtifactDeclaration{Paths: []string{"artifact.txt"}, Source: "out"})
	if err != nil || len(art.Artifacts) != 1 {
		t.Fatalf("declare job artifact = %+v, %v", art, err)
	}
	artifactDigest := art.Artifacts[0].Digest

	// Seed an unrelated unreferenced object to prove collection runs.
	freeSHA := testObjectSHA('7')
	freePath := writeObjectFixture(t, d.state, freeSHA, 9)

	rec, err = d.loadJobRec(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Finished = time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	d.jobRetention = time.Hour
	d.jobViewRetention = time.Hour

	plan, err := d.gcPlan(time.Now().UTC())
	if err != nil {
		t.Fatalf("gcPlan: %v", err)
	}
	if !plan.DryRun {
		t.Fatalf("gc plan not dry-run: %+v", plan)
	}
	foundFree := false
	for _, cand := range plan.BlobCandidates {
		if cand.SHA == evidenceHash {
			t.Fatalf("manifest-referenced evidence blob %s listed as GC candidate", evidenceHash)
		}
		if cand.SHA == freeSHA {
			foundFree = true
		}
	}
	if !foundFree {
		t.Fatalf("unreferenced object %s missing from GC candidates: %+v", freeSHA, plan.BlobCandidates)
	}

	apply, err := d.applyRetention(true, time.Now().UTC())
	if err != nil {
		t.Fatalf("applyRetention: %v", err)
	}
	if !apply.Applied || len(apply.Errors) != 0 {
		t.Fatalf("retention apply = %+v", apply)
	}
	if _, err := os.Stat(freePath); !os.IsNotExist(err) {
		t.Fatalf("unreferenced object not collected: %v", err)
	}
	if _, err := os.Stat(evidenceBlob); err != nil {
		t.Fatalf("GC removed manifest-referenced evidence blob: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.jobDir(orig.ID), "out")); !os.IsNotExist(err) {
		t.Fatalf("job scratch was not pruned by retention: %v", err)
	}

	after, err := d.loadJobRec(orig.ID)
	if err != nil {
		t.Fatalf("load job after GC: %v", err)
	}
	if after.Manifest == nil || after.Manifest.ID != manifestID ||
		len(after.Manifest.DatumResults) != len(orig.Manifest.DatumResults) ||
		after.Manifest.DatumResults[0].OutputFiles[0].Hash != evidenceHash {
		t.Fatalf("GC changed/lost manifest evidence: before=%+v after=%+v", orig.Manifest, after.Manifest)
	}
	if got, err := st.GetFile(orig.OutputCommit, "out.txt"); err != nil || string(got) != "evidence" {
		t.Fatalf("GC removed manifest-referenced output commit evidence: %q, %v", got, err)
	}

	c, _ := maServer(t, d)
	m, err := c.GetJobManifest(orig.ID)
	if err != nil {
		t.Fatalf("GetJobManifest after GC: %v", err)
	}
	if m.ID != manifestID || len(m.DatumResults) != 1 || m.DatumResults[0].OutputFiles[0].Hash != evidenceHash {
		t.Fatalf("manifest API after GC = %+v, want %s with %s", m, manifestID, evidenceHash)
	}
	artifact, err := c.GetJobArtifact(orig.ID, "artifact.txt")
	if err != nil || string(artifact) != "artifact-evidence" {
		t.Fatalf("artifact evidence after GC = %q, %v; want artifact-evidence", artifact, err)
	}

	// Explicit unavailability contract: captured evidence removed out of
	// band is reported as not-found/unavailable, never as stale bytes.
	if err := os.Remove(d.artifactBlobPath(orig.ID, artifactDigest)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetJobArtifact(orig.ID, "artifact.txt"); err == nil {
		t.Fatal("missing artifact blob was served as available")
	} else if !strings.Contains(err.Error(), "not found") && !strings.Contains(err.Error(), "no longer available") {
		t.Fatalf("missing artifact error = %v, want explicit not-found/unavailable", err)
	}
}

// TestCacheRevisionIdentityCrossFeature is combination 9 (worker
// cache x revision change): a cached/reused input always matches the
// requested digest and execution identity. The package-local content-store
// invariant is pinned separately by
// TestRevisionChangeNeverServesStaleBytes (internal/cache), and
// the full execution-identity equivalence contract by
// TestExecutionIdentityCacheEquivalenceKeyContract.
func TestCacheRevisionIdentityCrossFeature(t *testing.T) {
	payload1 := []byte("revision-one-content")
	payload2 := []byte("revision-two-content")
	digest1 := cachepkg.Digest(payload1)
	digest2 := cachepkg.Digest(payload2)
	c, _ := testCache(t, 1<<20)
	if stored, err := c.Put(digest1, payload1); err != nil || !stored {
		t.Fatalf("preload revision 1: stored=%v err=%v", stored, err)
	}

	// The host advertises only revision 1. Revision 2 at the same path must
	// ship full bytes under its own digest, never a cache reference.
	host := &execHost{Name: "ta-worker", CacheEnabled: true, CacheDigests: []string{digest1}}
	stale := cacheShipFile("input.txt", payload2, host, true)
	if stale.CacheRef || stale.Digest != digest2 || !bytes.Equal(stale.Data, payload2) {
		t.Fatalf("revision 2 shipped against revision 1 hint = %+v, want full bytes with digest %s", stale, digest2)
	}
	hit := cacheShipFile("input.txt", payload1, host, true)
	if !hit.CacheRef || hit.Digest != digest1 || len(hit.Data) != 0 {
		t.Fatalf("revision 1 match = %+v, want digest-only cache reference", hit)
	}

	// Asking the worker for revision 2 must miss without materializing
	// revision 1 bytes; the control-plane retry ships full bytes.
	missReq := execution.ExecRequest{
		Cname: "ta-cache-revision-miss",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "input.txt", Digest: digest2, CacheRef: true}}}},
	}
	miss := worker.Executor{Name: "worker-1", Cache: c}.Run(context.Background(), missReq, nil)
	if len(miss.MissingInputs) != 1 || miss.MissingInputs[0] != digest2 || len(miss.Outputs) != 0 {
		t.Fatalf("revision 2 cache miss = %+v, want missing %s and no outputs", miss, digest2)
	}
	fullReq := execution.ExecRequest{
		Cname: "ta-cache-revision-full",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "input.txt", Data: payload2, Digest: digest2}}}},
	}
	full := worker.Executor{Name: "worker-1", Cache: c}.Run(context.Background(), fullReq, nil)
	if full.Error != "" || full.PrimaryCode != 0 || len(full.Outputs) != 1 || !bytes.Equal(full.Outputs[0].Data, payload2) {
		t.Fatalf("revision 2 full shipment = %+v, want revision 2 output", full)
	}
	hitReq := execution.ExecRequest{
		Cname: "ta-cache-revision-hit",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "input.txt", Digest: digest2, CacheRef: true}}}},
	}
	got2 := worker.Executor{Name: "worker-1", Cache: c}.Run(context.Background(), hitReq, nil)
	if got2.Error != "" || len(got2.Outputs) != 1 || !bytes.Equal(got2.Outputs[0].Data, payload2) {
		t.Fatalf("revision 2 cache hit = %+v, want revision 2 output", got2)
	}
	got1, ok := c.Get(digest1)
	if !ok || !bytes.Equal(got1, payload1) {
		t.Fatalf("revision 1 cache entry changed: ok=%v data=%q", ok, got1)
	}

	// Execution identity is part of the reuse key too: a pipeline version
	// change invalidates the historical dedup cache hit.
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "ta-cache-identity",
			Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "true"}},
			Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
		},
		Version:    1,
		SpecCommit: "spec-1",
	}
	digest := reproDigest
	rec := &jobRec{
		ID: "ta-cache-job", Pipeline: pl.Pipeline.Name, Version: 1, SpecCommit: "spec-1",
		Transform: pl.Pipeline.Transform, Image: "alpine:3.21", ImageDigest: &digest,
	}
	id1 := computeJobExecutionIdentity(pl, rec)
	pl2 := pl
	pl2.Version = 2
	rec2 := *rec
	rec2.Version = 2
	id2 := computeJobExecutionIdentity(pl2, &rec2)
	if id1.Key() == "" || id1.Key() == id2.Key() {
		t.Fatalf("identity keys not version-sensitive: v1=%q v2=%q", id1.Key(), id2.Key())
	}
	state := datumState{Hash: "h1", Outcome: stateSuccess}
	state.SetExecutionIdentity(id1)
	dedup := map[string]datumState{"d1": state}
	dt := datum{ID: "d1", Hash: "h1"}
	if !datumplan.HistoricalHit(dedup, false, dt, id1) {
		t.Fatal("matching execution identity did not hit historical cache")
	}
	if datumplan.HistoricalHit(dedup, false, dt, id2) {
		t.Fatal("changed pipeline version reused historical cache entry")
	}
}
