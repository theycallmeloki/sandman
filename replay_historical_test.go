package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	datumplan "sandman/internal/datum"
)

// TestReplayFullVersionedRegressionV1V2V3 is the permanent regression for
// replay version isolation: v1 and v2 (and v3) execute against identical
// input, overwriting the live pipeline dedup table with the newer version's
// output. Replaying the original v1 job must execute the recorded v1
// transform and publish v1 output — never skip via live dedup and carry
// v2/v3 output. Replaying the original v2 job must likewise yield v2.
func TestReplayFullVersionedRegressionV1V2V3(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "same-input"})
	writeVersion := func(v string) *client.Transform {
		return &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", fmt.Sprintf("printf %s > \"${OUT}/out.txt\"", v)},
		}
	}
	p := client.Pipeline{
		Name:      "replay-versioned",
		Transform: writeVersion("v1"),
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	origV1 := rpTriggerAndWait(t, d, p.Name, cm)
	if origV1.State != stateSuccess {
		t.Fatalf("original v1 job = %s (%s)", origV1.State, origV1.Reason)
	}
	if got, err := st.GetFile(origV1.OutputCommit, "out.txt"); err != nil || string(got) != "v1" {
		t.Fatalf("original v1 output = %q, %v", got, err)
	}

	// Update to v2 with reprocess so the live dedup table records v2's
	// output for the identical datum content hash.
	p2 := p
	p2.Update = true
	p2.Reprocess = true
	p2.Transform = writeVersion("v2")
	rpSavePipeline(t, d, p2, 2)
	j2, err := d.runPipeline(p.Name, []string{cm.ID}, "")
	if err != nil {
		t.Fatalf("run v2: %v", err)
	}
	origV2 := rpWaitTerminal(t, d, j2.ID)
	if origV2.State != stateSuccess {
		t.Fatalf("v2 job = %s (%s)", origV2.State, origV2.Reason)
	}
	if got, err := st.GetFile(origV2.OutputCommit, "out.txt"); err != nil || string(got) != "v2" {
		t.Fatalf("v2 output = %q, %v", got, err)
	}

	// v3 again overwrites the live dedup table for the same datum hash.
	p3 := p
	p3.Update = true
	p3.Reprocess = true
	p3.Transform = writeVersion("v3")
	rpSavePipeline(t, d, p3, 3)
	j3, err := d.runPipeline(p.Name, []string{cm.ID}, "")
	if err != nil {
		t.Fatalf("run v3: %v", err)
	}
	origV3 := rpWaitTerminal(t, d, j3.ID)
	if origV3.State != stateSuccess {
		t.Fatalf("v3 job = %s (%s)", origV3.State, origV3.Reason)
	}
	if got, err := st.GetFile(origV3.OutputCommit, "out.txt"); err != nil || string(got) != "v3" {
		t.Fatalf("v3 output = %q, %v", got, err)
	}
	// Terminal job.json is persisted before settlement's deferred cleanup and
	// dedup write; wait for the job goroutine to finish before snapshotting
	// the live dedup table.
	waitForJobCleanup(t, d, "v3 job cleanup did not finish before live dedup snapshot", func() bool {
		return d.countRunningJobs() == 0
	})
	liveDedupPath := d.dedupPath(p.Name)
	liveDedupBefore, err := os.ReadFile(liveDedupPath)
	if err != nil {
		t.Fatalf("read live dedup: %v", err)
	}
	if !bytes.Contains(liveDedupBefore, []byte("v3")) {
		// The dedup table stores content hashes, not output content; assert
		// at least that the live table has a successful entry for a.txt.
		if !bytes.Contains(liveDedupBefore, []byte("a.txt")) || !bytes.Contains(liveDedupBefore, []byte(stateSuccess)) {
			t.Fatalf("live dedup does not hold v3 success state: %s", liveDedupBefore)
		}
	}
	liveMasterHead := st.HeadCommit(p.Name, "master")

	// Replay the original v1 job. It must execute the recorded v1 transform
	// (not skip via live dedup, which now belongs to v3).
	resV1, err := d.replayJob(origV1.ID, false)
	if err != nil {
		t.Fatalf("replay v1: %v", err)
	}
	if resV1.JobID == "" || resV1.PipelineVersion != 1 || resV1.Executed != 1 || resV1.Carried != 0 {
		t.Fatalf("v1 replay result = %+v", resV1)
	}
	if resV1.Identity == nil || resV1.Identity.PipelineVersion != 1 || resV1.Identity.ImageDigest != reproDigest {
		t.Fatalf("v1 replay identity = %+v", resV1.Identity)
	}
	if resV1.SideEffects == nil || !resV1.SideEffects.Historical || resV1.SideEffects.EgressEnabled ||
		resV1.SideEffects.StatsEnabled || resV1.SideEffects.DownstreamEnabled || resV1.SideEffects.DedupMode != client.DedupModeIsolated {
		t.Fatalf("v1 replay side-effect policy = %+v", resV1.SideEffects)
	}
	r1 := rpWaitTerminal(t, d, resV1.JobID)
	if r1.State != stateSuccess {
		t.Fatalf("replay v1 job = %s (%s)", r1.State, r1.Reason)
	}
	if got, err := st.GetFile(r1.OutputCommit, "out.txt"); err != nil || string(got) != "v1" {
		t.Fatalf("replayed v1 output = %q, %v; want v1 (not live dedup v3 output)", got, err)
	}
	if st.HeadCommit(p.Name, "master") != liveMasterHead {
		t.Fatalf("replay moved live output branch head")
	}
	liveDedupAfter, err := os.ReadFile(liveDedupPath)
	if err != nil {
		t.Fatalf("read live dedup after replay: %v", err)
	}
	if !bytes.Equal(liveDedupBefore, liveDedupAfter) {
		t.Fatalf("replay modified live pipeline dedup table:\nbefore=%s\nafter=%s", liveDedupBefore, liveDedupAfter)
	}
	if r1.SideEffects == nil || !r1.SideEffects.Historical || r1.SideEffects.OutputBranch != resV1.OutputBranch {
		t.Fatalf("replay job policy = %+v", r1.SideEffects)
	}
	// The isolated replay cache namespace exists separately from live dedup.
	cachePath := d.dedupNamespacePath(p.Name, dedupNamespaceForJob(r1))
	if cachePath == liveDedupPath {
		t.Fatalf("replay cache path %q collides with live dedup path", cachePath)
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("replay cache namespace was not written at %s: %v", cachePath, err)
	}

	// Replay the original v2 job against identical input while live dedup
	// and current pipeline are v3: must yield v2 output.
	resV2, err := d.replayJob(origV2.ID, false)
	if err != nil {
		t.Fatalf("replay v2: %v", err)
	}
	if resV2.PipelineVersion != 2 || resV2.Executed != 1 {
		t.Fatalf("v2 replay result = %+v", resV2)
	}
	r2 := rpWaitTerminal(t, d, resV2.JobID)
	if r2.State != stateSuccess {
		t.Fatalf("replay v2 job = %s (%s)", r2.State, r2.Reason)
	}
	if got, err := st.GetFile(r2.OutputCommit, "out.txt"); err != nil || string(got) != "v2" {
		t.Fatalf("replayed v2 output = %q, %v; want v2", got, err)
	}
	if st.HeadCommit(p.Name, "master") != liveMasterHead {
		t.Fatalf("v2 replay moved live output branch head")
	}
	liveDedupAfterV2, err := os.ReadFile(liveDedupPath)
	if err != nil {
		t.Fatalf("read live dedup after v2 replay: %v", err)
	}
	if !bytes.Equal(liveDedupBefore, liveDedupAfterV2) {
		t.Fatalf("v2 replay modified live pipeline dedup table")
	}
}

// TestReplayFailedOnlyCarriesOriginalImmutableOutputs pins the failed-only
// replay correctness fix: successful datums are carried from the original
// job's durable per-datum outputs with identity validation, never from the
// live pipeline dedup table (which newer versions have overwritten).
func TestReplayFailedOnlyCarriesOriginalImmutableOutputs(t *testing.T) {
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
		Name:      "replay-failed-carry",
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
	if len(orig.DatumResults) != 2 {
		t.Fatalf("original durable datum results = %+v", orig.DatumResults)
	}
	if len(orig.DatumResults["a.txt"].Files) == 0 {
		t.Fatalf("original a.txt result has no immutable output files: %+v", orig.DatumResults["a.txt"])
	}

	// Newer v2 writes V2A/V2B and overwrites the live dedup table.
	p2 := p
	p2.Update = true
	p2.Reprocess = true
	p2.Transform = &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", v2Script}}
	rpSavePipeline(t, d, p2, 2)
	j2, err := d.runPipeline(p.Name, []string{cm.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	v2Job := rpWaitTerminal(t, d, j2.ID)
	if v2Job.State != stateSuccess {
		t.Fatalf("v2 job = %s (%s)", v2Job.State, v2Job.Reason)
	}
	if got, err := st.GetFile(v2Job.OutputCommit, "a.txt"); err != nil || string(got) != "V2A" {
		t.Fatalf("v2 output a = %q, %v", got, err)
	}
	// Terminal job.json is persisted before settlement's best-effort dedup
	// write; wait for the job goroutine to finish before snapshotting.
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
		t.Fatalf("failed-only counts = %+v, want replayed/executed=1 skipped/carried=1 unreplayable=0", res)
	}
	if len(res.CarriedOutputs) != 1 {
		t.Fatalf("carried outputs = %+v, want 1", res.CarriedOutputs)
	}
	carried := res.CarriedOutputs[0]
	if carried.DatumID != "a.txt" || carried.OriginalJobID != orig.ID || carried.OriginalOutputCommit != orig.OutputCommit || !carried.Verified {
		t.Fatalf("carried output evidence = %+v", carried)
	}
	if carried.Identity.PipelineVersion != 1 || carried.Identity.ImageDigest != reproDigest || len(carried.Files) == 0 {
		t.Fatalf("carried output identity/files = %+v", carried)
	}
	replayed := rpWaitTerminal(t, d, res.JobID)
	if replayed.State != stateSuccess {
		t.Fatalf("failed-only replay = %s (%s)", replayed.State, replayed.Reason)
	}
	// a.txt is the carried original v1 output (not live-dedup V2A);
	// b.txt is freshly executed by v1.
	if got, err := st.GetFile(replayed.OutputCommit, "a.txt"); err != nil || string(got) != "V1A" {
		t.Fatalf("carried a.txt = %q, %v; want original immutable V1A", got, err)
	}
	if got, err := st.GetFile(replayed.OutputCommit, "b.txt"); err != nil || string(got) != "V1B" {
		t.Fatalf("replayed b.txt = %q, %v; want V1B", got, err)
	}
	liveDedupAfter, err := os.ReadFile(d.dedupPath(p.Name))
	if err != nil {
		t.Fatalf("read live dedup after replay: %v", err)
	}
	if !bytes.Equal(liveDedupBefore, liveDedupAfter) {
		t.Fatalf("failed-only replay modified live pipeline dedup table")
	}
	if replayed.SideEffects == nil || !replayed.SideEffects.Historical {
		t.Fatalf("replay job missing historical policy: %+v", replayed.SideEffects)
	}
	if replayed.DatumResults["a.txt"].Outcome != stateSkipped {
		t.Fatalf("replay job datum result a = %+v", replayed.DatumResults["a.txt"])
	}
}

// TestReplayFailedOnlyCrossVersionPreservesOriginalSuccessesAfterReload is
// the permanent failed-only replay carry regression: an original job succeeds
// on some datums and fails on others; a newer pipeline version later succeeds
// on every datum
// and overwrites the live dedup table. After a restart/reload, failed-only
// replay of the original job must carry only the original job's immutable
// successes, execute only the original failures under the original
// transform, publish no newer-transform outputs, and expose the per-datum
// provenance in both job records and manifests.
func TestReplayFailedOnlyCrossVersionPreservesOriginalSuccessesAfterReload(t *testing.T) {
	d, st, rr := rpNewDaemon(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{
		"a.txt": "A", "b.txt": "B", "c.txt": "C", "d.txt": "D",
	})
	v1Script := `if { [ -f "${in}/b.txt" ] || [ -f "${in}/d.txt" ]; } && [ ! -f "$HOME/ok" ]; then exit 1; fi; for f in a b c d; do if [ -f "${in}/$f.txt" ]; then printf "V1$f" > "${OUT}/$f.txt"; fi; done`
	v2Script := `for f in a b c d; do if [ -f "${in}/$f.txt" ]; then printf "V2$f" > "${OUT}/$f.txt"; fi; done`
	p := client.Pipeline{
		Name:      "replay-failed-cross-version",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", v1Script}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateFailure {
		t.Fatalf("original job = %s (%s), want failure", orig.State, orig.Reason)
	}
	for _, id := range []string{"a.txt", "c.txt"} {
		if orig.DatumStates[id] != stateSuccess {
			t.Fatalf("original %s state = %q, want success (all=%v)", id, orig.DatumStates[id], orig.DatumStates)
		}
		res := orig.DatumResults[id]
		if res.Outcome != stateSuccess || len(res.Files) == 0 || res.OutputCommit != orig.OutputCommit {
			t.Fatalf("original %s immutable result = %+v, commit=%q", id, res, orig.OutputCommit)
		}
	}
	for _, id := range []string{"b.txt", "d.txt"} {
		if orig.DatumStates[id] != stateFailed {
			t.Fatalf("original %s state = %q, want failed (all=%v)", id, orig.DatumStates[id], orig.DatumStates)
		}
	}
	origManifest := orig.Manifest
	if origManifest == nil || len(origManifest.DatumResults) != 4 {
		t.Fatalf("original manifest datum results = %+v", origManifest)
	}
	origAHash := orig.DatumResults["a.txt"].Files[0].Hash
	origCHash := orig.DatumResults["c.txt"].Files[0].Hash
	if origAHash == "" || origCHash == "" {
		t.Fatal("original successes have no immutable output blob refs")
	}

	// Newer v2 succeeds on every datum and overwrites the live dedup table.
	p2 := p
	p2.Update = true
	p2.Reprocess = true
	p2.Transform = &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", v2Script}}
	rpSavePipeline(t, d, p2, 2)
	j2, err := d.runPipeline(p.Name, []string{cm.ID}, "")
	if err != nil {
		t.Fatalf("run v2: %v", err)
	}
	v2Job := rpWaitTerminal(t, d, j2.ID)
	if v2Job.State != stateSuccess {
		t.Fatalf("v2 job = %s (%s)", v2Job.State, v2Job.Reason)
	}
	for _, id := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		if got, err := st.GetFile(v2Job.OutputCommit, id); err != nil || string(got) != "V2"+strings.TrimSuffix(id, ".txt") {
			t.Fatalf("v2 output %s = %q, %v; want newer transform output", id, got, err)
		}
	}
	// Terminal job.json is persisted before settlement's best-effort dedup
	// write; wait for the job goroutine to finish before snapshotting.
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

	// Restart/reload: a fresh daemon over the same durable state must see
	// the original job's immutable per-datum mapping unchanged.
	d2 := &daemon{state: d.state, name: "restarted", store: st, runner: rr, running: map[string]*runningJob{}}
	origReloaded, err := d2.loadJobRec(orig.ID)
	if err != nil {
		t.Fatalf("reload original job: %v", err)
	}
	if origReloaded.DatumResults["a.txt"].Files[0].Hash != origAHash ||
		origReloaded.DatumResults["c.txt"].Files[0].Hash != origCHash {
		t.Fatalf("reload changed original datum outputs: %+v", origReloaded.DatumResults)
	}
	if origReloaded.Manifest == nil || len(origReloaded.Manifest.DatumResults) != 4 {
		t.Fatalf("reload lost original manifest datum evidence: %+v", origReloaded.Manifest)
	}

	res, err := d2.replayJob(orig.ID, true)
	if err != nil {
		t.Fatalf("failed-only replay: %v", err)
	}
	if res.Replayed != 2 || res.Skipped != 2 || res.Unreplayable != 0 || res.Executed != 2 || res.Carried != 2 {
		t.Fatalf("failed-only counts = %+v, want replayed/executed=2 skipped/carried=2 unreplayable=0", res)
	}
	if len(res.CarriedOutputs) != 2 {
		t.Fatalf("carried outputs = %+v, want 2", res.CarriedOutputs)
	}
	for _, co := range res.CarriedOutputs {
		if co.OriginalJobID != orig.ID || co.OriginalOutputCommit != orig.OutputCommit || !co.Verified || len(co.Files) == 0 {
			t.Fatalf("carried output evidence = %+v", co)
		}
		switch co.DatumID {
		case "a.txt":
			if co.Files[0].Hash != origAHash || co.Files[0].Size == 0 {
				t.Fatalf("carried a.txt files = %+v, want original blob %s", co.Files, origAHash)
			}
		case "c.txt":
			if co.Files[0].Hash != origCHash || co.Files[0].Size == 0 {
				t.Fatalf("carried c.txt files = %+v, want original blob %s", co.Files, origCHash)
			}
		default:
			t.Fatalf("unexpected carried datum %q", co.DatumID)
		}
	}
	replayed := rpWaitTerminal(t, d2, res.JobID)
	if replayed.State != stateSuccess {
		t.Fatalf("failed-only replay = %s (%s)", replayed.State, replayed.Reason)
	}
	// Original successes are preserved byte-for-byte; only original failures
	// were executed by the original v1 transform. No V2 output appears.
	for id, want := range map[string]string{"a.txt": "V1a", "b.txt": "V1b", "c.txt": "V1c", "d.txt": "V1d"} {
		if got, err := st.GetFile(replayed.OutputCommit, id); err != nil || string(got) != want {
			t.Fatalf("replayed output %s = %q, %v; want %q", id, got, err, want)
		}
		shouldBeV2 := "V2" + strings.TrimSuffix(id, ".txt")
		if got, err := st.GetFile(replayed.OutputCommit, id); err == nil && string(got) == shouldBeV2 {
			t.Fatalf("replayed output %s mixed newer transform output %q", id, got)
		}
	}
	// The replay's job record and manifest expose per-datum provenance:
	// carried datums point at the original job/output commit and the replay
	// commit owns the published result; recovered datums own the replay commit.
	for _, id := range []string{"a.txt", "c.txt"} {
		r := replayed.DatumResults[id]
		if r.Outcome != stateSkipped || r.CarriedFromJob != orig.ID ||
			r.CarriedFromOutputCommit != orig.OutputCommit || r.OutputCommit != replayed.OutputCommit {
			t.Fatalf("replayed carried datum %s = %+v", id, r)
		}
	}
	for _, id := range []string{"b.txt", "d.txt"} {
		r := replayed.DatumResults[id]
		if r.Outcome != stateSuccess || r.CarriedFromJob != "" || r.OutputCommit != replayed.OutputCommit || len(r.Files) == 0 {
			t.Fatalf("replayed recovered datum %s = %+v", id, r)
		}
	}
	if replayed.Manifest == nil || len(replayed.Manifest.DatumResults) != 4 {
		t.Fatalf("replay manifest datum results = %+v", replayed.Manifest)
	}
	for _, dr := range replayed.Manifest.DatumResults {
		switch dr.DatumID {
		case "a.txt", "c.txt":
			if dr.CarriedFromJob != orig.ID || dr.CarriedFromOutputCommit != orig.OutputCommit ||
				dr.OutputCommit != replayed.OutputCommit || len(dr.OutputFiles) == 0 {
				t.Fatalf("replay manifest carried result = %+v", dr)
			}
		default:
			if dr.CarriedFromJob != "" || dr.OutputCommit != replayed.OutputCommit || len(dr.OutputFiles) == 0 {
				t.Fatalf("replay manifest recovered result = %+v", dr)
			}
		}
	}
	// Original manifest stays byte-for-byte immutable and never adopts v2 refs.
	origAfter, err := d2.loadJobRec(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if origAfter.Manifest == nil || origAfter.Manifest.ID != origManifest.ID {
		t.Fatalf("original manifest changed across replay: before=%s after=%+v", origManifest.ID, origAfter.Manifest)
	}
	if origAfter.DatumResults["a.txt"].Files[0].Hash != origAHash || origAfter.DatumResults["c.txt"].Files[0].Hash != origCHash {
		t.Fatalf("original datum results changed across replay: %+v", origAfter.DatumResults)
	}
	liveDedupAfter, err := os.ReadFile(d.dedupPath(p.Name))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(liveDedupBefore, liveDedupAfter) {
		t.Fatalf("failed-only replay modified live pipeline dedup table")
	}
}

// TestReplayFailedOnlyRejectsWrongVersionCarriedOutput pins that a carried
// result whose recorded identity does not match the original/replay
// execution identity is rejected before any replay job is created.
func TestReplayFailedOnlyRejectsWrongVersionCarriedOutput(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A", "b.txt": "B"})
	script := `if [ -f "${in}/b.txt" ]; then exit 1; fi; printf V1A > "${OUT}/a.txt"`
	p := client.Pipeline{
		Name:      "replay-wrong-carry",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", script}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateFailure {
		t.Fatalf("original job = %s (%s)", orig.State, orig.Reason)
	}
	if orig.DatumStates["a.txt"] != stateSuccess || orig.DatumStates["b.txt"] != stateFailed {
		t.Fatalf("original datum states = %v", orig.DatumStates)
	}
	// Tamper the recorded carried result with a wrong pipeline version.
	res := orig.DatumResults["a.txt"]
	res.PipelineVersion = 2
	orig.DatumResults["a.txt"] = res
	if err := d.saveJob(orig); err != nil {
		t.Fatal(err)
	}
	before := len(d.mustListJobs())
	replayRes, err := d.replayJob(orig.ID, true)
	if err != nil {
		t.Fatalf("failed-only replay should report unreplayable, not error: %v", err)
	}
	if replayRes.JobID != "" {
		t.Fatalf("wrong-version carried output launched replay job %s", replayRes.JobID)
	}
	if replayRes.Unreplayable == 0 || replayRes.Replayed != 0 {
		t.Fatalf("wrong-version carry result = %+v", replayRes)
	}
	if len(replayRes.CarriedOutputs) != 1 || replayRes.CarriedOutputs[0].Verified {
		t.Fatalf("carried output should be unverified: %+v", replayRes.CarriedOutputs)
	}
	foundReason := false
	for _, r := range replayRes.UnreplayableReasons {
		if strings.Contains(r, "execution identity mismatch") {
			foundReason = true
		}
	}
	if !foundReason {
		t.Fatalf("wrong-version reasons = %v", replayRes.UnreplayableReasons)
	}
	if got := len(d.mustListJobs()); got != before {
		t.Fatalf("rejected replay created a job: %d -> %d", before, got)
	}
}

// TestReplayCacheNamespaceIsolatedAcrossRestart covers the isolated replay
// cache namespace: lookups/writes never read or overwrite live pipeline
// dedup state and survive a daemon restart.
func TestReplayCacheNamespaceIsolatedAcrossRestart(t *testing.T) {
	d, _, _ := rpNewDaemon(t)
	live := map[string]datumState{
		"d1": {Hash: "hash-v3", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: "v3"}}},
	}
	if err := d.saveDedup("pipe", live); err != nil {
		t.Fatal(err)
	}
	livePath := d.dedupPath("pipe")
	liveBefore, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatal(err)
	}
	replay := map[string]datumState{
		"d1": {Hash: "hash-v3", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: "v1"}}},
	}
	if err := d.saveDedupNamespace("pipe", "replay-orig-1", replay); err != nil {
		t.Fatal(err)
	}
	if got := d.loadDedup("pipe"); got["d1"].Files[0].Hash != "v3" {
		t.Fatalf("live dedup influenced by replay write: %+v", got)
	}
	if got := d.loadDedupNamespace("pipe", "replay-orig-1"); got["d1"].Files[0].Hash != "v1" {
		t.Fatalf("replay cache lookup = %+v", got)
	}
	liveAfter, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(liveBefore, liveAfter) {
		t.Fatalf("replay cache write changed live dedup file")
	}
	if d.dedupNamespacePath("pipe", "replay-orig-1") == livePath {
		t.Fatalf("replay cache path collides with live dedup path")
	}

	// Restart: a fresh daemon over the same state still reads the replay
	// namespace (and still has the untouched live table).
	d2 := &daemon{state: d.state, name: "restarted", store: d.store, running: map[string]*runningJob{}}
	if got := d2.loadDedupNamespace("pipe", "replay-orig-1"); got["d1"].Files[0].Hash != "v1" {
		t.Fatalf("replay cache after restart = %+v", got)
	}
	if got := d2.loadDedup("pipe"); got["d1"].Files[0].Hash != "v3" {
		t.Fatalf("live dedup after restart = %+v", got)
	}
	// A new replay namespace write still does not touch live.
	if err := d2.saveDedupNamespace("pipe", "replay-orig-2", replay); err != nil {
		t.Fatal(err)
	}
	liveAfterRestart, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(liveBefore, liveAfterRestart) {
		t.Fatalf("replay namespace write after restart changed live dedup")
	}
}

// TestExecutionIdentityCacheEquivalenceKeyContract covers every component
// of the version-aware equivalence key: a mismatch in any component is a
// cache miss, never a reused prior datum result.
func TestExecutionIdentityCacheEquivalenceKeyContract(t *testing.T) {
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:        "identity-pipe",
			Transform:   &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "echo v1"}, Env: map[string]string{"A": "1"}},
			Input:       &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
			Parallelism: &client.Parallelism{Constant: 2},
			ChunkSpec:   &client.ChunkSpec{Number: 1},
		},
		Version:    1,
		SpecCommit: "spec-1",
	}
	digest := reproDigest
	rec := &jobRec{
		ID: "identity-job", Pipeline: pl.Pipeline.Name, Version: 1, SpecCommit: "spec-1",
		Transform: pl.Pipeline.Transform, Image: pl.Pipeline.Transform.Image, ImageDigest: &digest,
	}
	base := computeJobExecutionIdentity(pl, rec)
	if base.PipelineVersion != 1 || base.SpecCommit != "spec-1" || base.TransformHash == "" ||
		base.ImageDigest != digest || base.ExecutionConfigHash == "" {
		t.Fatalf("base identity incomplete: %+v", base)
	}
	if base.Key() == "" {
		t.Fatal("identity key empty")
	}
	dt := datum{ID: "d1", Hash: "h1"}
	st := datumState{Hash: "h1", Outcome: stateSuccess}
	st.SetExecutionIdentity(base)
	dedup := map[string]datumState{"d1": st}
	if !datumplan.HistoricalHit(dedup, false, dt, base) {
		t.Fatal("same identity must hit the historical cache")
	}
	if datumplan.HistoricalHit(dedup, true, dt, base) {
		t.Fatal("reprocess must bypass historical cache")
	}

	mutations := []struct {
		name      string
		keyChange bool
		mutate    func() (pipelineRec, *jobRec, datum)
	}{
		{"pipelineVersion", true, func() (pipelineRec, *jobRec, datum) {
			c := *rec
			c.Version = 2
			return pl, &c, dt
		}},
		{"specCommit", true, func() (pipelineRec, *jobRec, datum) {
			c := *rec
			c.SpecCommit = "spec-2"
			return pl, &c, dt
		}},
		{"transform", true, func() (pipelineRec, *jobRec, datum) {
			p := pl
			t := *pl.Pipeline.Transform
			t.Cmd = []string{"sh", "-c", "echo v2"}
			p.Pipeline.Transform = &t
			c := *rec
			c.Transform = &t
			return p, &c, dt
		}},
		{"imageDigest", true, func() (pipelineRec, *jobRec, datum) {
			d2 := "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
			c := *rec
			c.ImageDigest = &d2
			return pl, &c, dt
		}},
		{"executionConfig", true, func() (pipelineRec, *jobRec, datum) {
			p := pl
			p.Pipeline.Parallelism = &client.Parallelism{Constant: 3}
			return p, rec, dt
		}},
		{"datumContentHash", false, func() (pipelineRec, *jobRec, datum) {
			return pl, rec, datum{ID: "d1", Hash: "h2"}
		}},
	}
	keys := map[string]bool{base.Key(): true}
	for _, tc := range mutations {
		p, r, d := tc.mutate()
		got := computeJobExecutionIdentity(p, r)
		if tc.keyChange {
			if got.Key() == base.Key() {
				t.Errorf("%s change did not change identity key: %+v", tc.name, got)
			}
			if keys[got.Key()] {
				t.Errorf("%s produced duplicate identity key", tc.name)
			}
			keys[got.Key()] = true
		}
		if datumplan.HistoricalHit(dedup, false, d, got) {
			t.Errorf("%s mismatch incorrectly hit historical cache", tc.name)
		}
	}
}
