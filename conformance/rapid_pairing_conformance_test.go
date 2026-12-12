// Rapid input pairing: commits that land back-to-back, before the previous
// wave has settled, are the window in which the trigger-to-request mapping
// is easiest to lose. The contract is stated by the input documentation and
// the scheduler:
//
//   - Every finished commit on a consumed branch triggers exactly one job:
//     the revision that fired the trigger is anchored on its own side
//     (pairHeadsForCommit), and every other side contributes its current
//     finished head at trigger time.
//   - Duplicate suppression is keyed on the exact input set: two triggers
//     that resolve to the same pairing coalesce into one wave, and two
//     triggers that resolve to different pairings both run. A wave is never
//     dropped and never duplicated.
//   - Job records, input pairings, and output commits are deterministic
//     under a controlled commit order: the commit-finish response is only
//     written after the commit's trigger has recorded its job, so finishing
//     commits sequentially fixes the order in which pairings resolve.
//
// The daemon under test is the process backend the rest of this suite uses.
// The tests seed both sides of a cross/union before the burst, so no side is
// empty at trigger time: a job that starts with an empty side may pick that
// side's head up later, which is a deliberate catch-up path of its own and
// not what these pairing tests are about. Every wait is a terminal wait
// (WaitJob / poll for settled), never a fixed sleep.
package conformance

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

// TestRapidPairingConformance covers the rapid-commit pairing contract for
// a single input, cross inputs (one side and both sides advancing), union
// inputs, and a failure on one side while the other advances. Every subtest
// asserts the same three invariants over the wave set its burst created:
// each triggering commit anchors exactly one wave, no two waves share an
// input set, and a repeated identical burst produces the same pairing shape.
func TestRapidPairingConformance(t *testing.T) {
	t.Run("two commits on one side", rapidTwoCommitsOneSide)
	t.Run("both sides advance together", rapidBothSidesAdvance)
	t.Run("cross inputs", rapidCrossInputs)
	t.Run("union inputs", rapidUnionInputs)
	t.Run("failure while the other side advances", rapidOneSideFails)
}

// rapidTwoCommitsOneSide: two commits on a single watched branch land
// back-to-back. Both waves must exist, each consumes exactly the commit
// that triggered it, successive jobs run in commit order, and the same
// pattern repeats with identical shape when the burst is replayed.
func rapidTwoCommitsOneSide(t *testing.T) {
	repo := uniq(t)
	mustRepo(t, repo)
	pipe := uniq(t)
	mustPipeline(t, client.Pipeline{
		Name:      pipe,
		Transform: copyTransform(repo),
		Input:     &client.Input{Repo: repo, Glob: "/*"},
	})
	cleanupPipeline(t, pipe)

	a1 := commitFiles(t, repo, "master", map[string]string{"f1": "one\n"})
	a2 := commitFiles(t, repo, "master", map[string]string{"f2": "two\n"})

	jobs1 := rapidPairedJobs(t, pipe, nil, 2, "first rapid pair")
	rapidAssertPairings(t, "first rapid pair", jobs1, "success", []string{a1.ID}, []string{a2.ID})
	rapidAssertAnchored(t, "first rapid pair", jobs1, []string{a1.ID, a2.ID})

	// Each wave read the revision that triggered it: the first job's view
	// holds f1 only, the second job's view (a parent of it) holds both.
	first := rapidJobFor(t, jobs1, a1.ID)
	second := rapidJobFor(t, jobs1, a2.ID)
	if got, err := c.GetFile(first.OutputCommit, "f1"); err != nil || string(got) != "one\n" {
		t.Fatalf("first wave f1 = %q (%v), want %q", got, err, "one\n")
	}
	if _, err := c.GetFile(first.OutputCommit, "f2"); err == nil {
		t.Fatalf("first wave output contains f2; the job must read exactly the triggering revision")
	}
	if got, err := c.GetFile(second.OutputCommit, "f2"); err != nil || string(got) != "two\n" {
		t.Fatalf("second wave f2 = %q (%v), want %q", got, err, "two\n")
	}
	if got, err := c.GetFile(second.OutputCommit, "f1"); err != nil || string(got) != "one\n" {
		t.Fatalf("second wave f1 = %q (%v), want %q (the commit's accumulated view)", got, err, "one\n")
	}
	started1, err1 := time.Parse(time.RFC3339Nano, first.Started)
	started2, err2 := time.Parse(time.RFC3339Nano, second.Started)
	if err1 != nil || err2 != nil {
		t.Fatalf("parse job start times %q / %q: %v / %v", first.Started, second.Started, err1, err2)
	}
	if started1.After(started2) {
		t.Fatalf("job for %s started after job for %s: successive waves must queue in commit order", a1.ID, a2.ID)
	}

	// Replay the same controlled burst: the second pair must have the same
	// pairing shape as the first (one fresh single-commit wave each).
	before := rapidJobIDs(t, pipe)
	a3 := commitFiles(t, repo, "master", map[string]string{"f3": "three\n"})
	a4 := commitFiles(t, repo, "master", map[string]string{"f4": "four\n"})
	jobs2 := rapidPairedJobs(t, pipe, before, 2, "second rapid pair")
	rapidAssertPairings(t, "second rapid pair", jobs2, "success", []string{a3.ID}, []string{a4.ID})
	rapidAssertAnchored(t, "second rapid pair", jobs2, []string{a3.ID, a4.ID})
	if s1, s2 := rapidShape(jobs1, map[string]string{a1.ID: "c0", a2.ID: "c1"}),
		rapidShape(jobs2, map[string]string{a3.ID: "c0", a4.ID: "c1"}); s1 != s2 {
		t.Fatalf("replayed burst pairing shape = %s, first burst = %s: rapid pairing is not deterministic", s2, s1)
	}

	// Both bursts together: every commit anchored exactly once, four jobs.
	all := rapidJobsNow(t, pipe)
	if len(all) != 4 {
		t.Fatalf("pipeline has %d jobs after two pairs, want 4", len(all))
	}
	rapidAssertAnchored(t, "two rapid pairs", all, []string{a1.ID, a2.ID, a3.ID, a4.ID})
}

// rapidBothSidesAdvance: A1 and B1 are finished back-to-back on the two
// sides of a cross. With both sides seeded, each trigger pairs its own
// fresh revision with the other side's head at that instant: A1 pairs with
// the seeded B head, B1 pairs with A1. Both waves run, no wave is lost or
// duplicated, and a second identical burst resolves to the same shape
// (fresh side paired with the previous head, then with the fresh pair).
func rapidBothSidesAdvance(t *testing.T) {
	aRepo, bRepo := uniq(t)+"a", uniq(t)+"b"
	mustRepo(t, aRepo)
	mustRepo(t, bRepo)
	pipe := uniq(t)
	mustPipeline(t, client.Pipeline{
		Name: pipe,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", "cat ${a}/* ${b}/* >> ${OUT}/file"},
		},
		Input: &client.Input{Cross: []client.Input{
			{Name: "a", Repo: aRepo, Glob: "/*"},
			{Name: "b", Repo: bRepo, Glob: "/*"},
		}},
	})
	cleanupPipeline(t, pipe)

	// Seed both legs so no trigger in the burst resolves an empty side.
	// Each side's first commit is settled before the next, so the seed
	// itself never races the empty-side catch-up path (that path has its
	// own tests; here the burst must start from two settled heads).
	commitFiles(t, aRepo, "master", map[string]string{"a0.txt": "A0\n"})
	rapidWaitIdle(t, pipe)
	seedB := commitFiles(t, bRepo, "master", map[string]string{"b0.txt": "B0\n"})
	rapidWaitIdle(t, pipe)
	before := rapidJobIDs(t, pipe)

	a1 := commitFiles(t, aRepo, "master", map[string]string{"a1.txt": "A1\n"})
	b1 := commitFiles(t, bRepo, "master", map[string]string{"b1.txt": "B1\n"})
	jobs1 := rapidPairedJobs(t, pipe, before, 2, "first cross burst")
	rapidAssertPairings(t, "first cross burst", jobs1, "success",
		[]string{a1.ID, seedB.ID}, []string{a1.ID, b1.ID})
	rapidAssertAnchored(t, "first cross burst", jobs1, []string{a1.ID, b1.ID})

	// The coherent pairing wave read both fresh revisions; the earlier
	// wave read A1 against the seeded B head. Both waves contain A1 (it is
	// the other side's head in the second), so select them by exact set.
	coherent := rapidJobWithSet(t, jobs1, []string{a1.ID, b1.ID})
	for _, want := range [][2]string{
		{"a0.txt", "A0\n"}, {"a1.txt", "A1\n"}, {"b0.txt", "B0\n"}, {"b1.txt", "B1\n"},
	} {
		out, err := c.GetFile(coherent.OutputCommit, "file")
		if err != nil {
			t.Fatalf("read coherent wave output: %v", err)
		}
		if !strings.Contains(string(out), want[1]) {
			t.Fatalf("coherent wave output %q does not contain %s (%q): both sides' heads must be paired", out, want[0], want[1])
		}
	}
	earlier := rapidJobWithSet(t, jobs1, []string{a1.ID, seedB.ID})
	out, err := c.GetFile(earlier.OutputCommit, "file")
	if err != nil {
		t.Fatalf("read earlier wave output: %v", err)
	}
	if !strings.Contains(string(out), "A1\n") || !strings.Contains(string(out), "B0\n") {
		t.Fatalf("earlier wave output = %q, want A1 paired with the seeded B head", out)
	}
	if strings.Contains(string(out), "B1\n") {
		t.Fatalf("earlier wave output = %q: it must pair A1 with the head at trigger time (B0), not the later B1", out)
	}

	// Replay: both sides advance together again. The pairing shape must be
	// identical (fresh A with the previous B head, then fresh A with fresh B).
	before = rapidJobIDs(t, pipe)
	a2 := commitFiles(t, aRepo, "master", map[string]string{"a2.txt": "A2\n"})
	b2 := commitFiles(t, bRepo, "master", map[string]string{"b2.txt": "B2\n"})
	jobs2 := rapidPairedJobs(t, pipe, before, 2, "second cross burst")
	rapidAssertPairings(t, "second cross burst", jobs2, "success",
		[]string{a2.ID, b1.ID}, []string{a2.ID, b2.ID})
	rapidAssertAnchored(t, "second cross burst", jobs2, []string{a2.ID, b2.ID})
	if s1, s2 := rapidShape(jobs1, map[string]string{a1.ID: "c0", b1.ID: "c1"}),
		rapidShape(jobs2, map[string]string{a2.ID: "c0", b2.ID: "c1"}); s1 != s2 {
		t.Fatalf("replayed cross burst pairing shape = %s, first burst = %s: rapid pairing is not deterministic", s2, s1)
	}
}

// rapidCrossInputs: rapid commits on one cross side, then a commit on the
// other, each anchored to its own wave. The final pairing enumerates the
// full cartesian product of both sides' current files; no datum is lost.
func rapidCrossInputs(t *testing.T) {
	cRepo, dRepo := uniq(t)+"c", uniq(t)+"d"
	mustRepo(t, cRepo)
	mustRepo(t, dRepo)
	pipe := uniq(t)
	mustPipeline(t, client.Pipeline{
		Name: pipe,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", "cat ${c}/* ${d}/* >> ${OUT}/file"},
		},
		Input: &client.Input{Cross: []client.Input{
			{Name: "c", Repo: cRepo, Glob: "/*"},
			{Name: "d", Repo: dRepo, Glob: "/*"},
		}},
	})
	cleanupPipeline(t, pipe)

	// Seed: 2 files on C, 3 on D — the seeding pairing is 6 datums. Each
	// side settles before the next, so no empty-side catch-up races the
	// seeding pairing.
	seedC := commitFiles(t, cRepo, "master", map[string]string{
		"c0": "C0\n", "c1": "C1\n",
	})
	rapidWaitIdle(t, pipe)
	seedD := commitFiles(t, dRepo, "master", map[string]string{
		"d0": "D0\n", "d1": "D1\n", "d2": "D2\n",
	})
	rapidWaitIdle(t, pipe)
	seedJobs := rapidJobsNow(t, pipe)
	seedPair := rapidJobWithSet(t, seedJobs, []string{seedC.ID, seedD.ID})
	if seedPair.Processed+seedPair.Skipped != 6 {
		t.Fatalf("seeding pairing covered %d datums (processed %d, skipped %d), want 6",
			seedPair.Processed+seedPair.Skipped, seedPair.Processed, seedPair.Skipped)
	}
	before := rapidJobIDs(t, pipe)

	// Burst: two commits on C land together, then D advances. Each C
	// revision pairs with the current D head; the final D commit pairs the
	// newest C revision with the newest D revision (4 x 4 = 16 datums).
	c1 := commitFiles(t, cRepo, "master", map[string]string{"c2": "C2\n"})
	c2 := commitFiles(t, cRepo, "master", map[string]string{"c3": "C3\n"})
	d1 := commitFiles(t, dRepo, "master", map[string]string{"d3": "D3\n"})

	jobs := rapidPairedJobs(t, pipe, before, 3, "cross burst")
	rapidAssertPairings(t, "cross burst", jobs, "success",
		[]string{c1.ID, seedD.ID},
		[]string{c2.ID, seedD.ID},
		[]string{c2.ID, d1.ID},
	)
	rapidAssertAnchored(t, "cross burst", jobs, []string{c1.ID, c2.ID, d1.ID})

	last := rapidJobFor(t, jobs, d1.ID)
	if last.Processed+last.Skipped != 16 {
		t.Fatalf("final pairing covered %d datums (processed %d, skipped %d), want 16 (4 C files x 4 D files)",
			last.Processed+last.Skipped, last.Processed, last.Skipped)
	}
	out, err := c.GetFile(last.OutputCommit, "file")
	if err != nil {
		t.Fatalf("read final pairing output: %v", err)
	}
	for _, want := range []string{"C0\n", "C3\n", "D0\n", "D3\n"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("final pairing output %q does not contain %q: every current file must be paired", out, want)
		}
	}

	// The final head's datum set is enumerable and complete (4 x 4).
	datums, err := c.EnumerateDatums(client.Input{Cross: []client.Input{
		{Name: "c", Repo: cRepo, Glob: "/*"},
		{Name: "d", Repo: dRepo, Glob: "/*"},
	}})
	if err != nil {
		t.Fatalf("enumerate final datums: %v", err)
	}
	if len(datums) != 16 {
		t.Fatalf("final head enumerates %d datums, want 16", len(datums))
	}
}

// rapidUnionInputs: a union of two repos, each side advancing in the same
// rapid pair. Each wave merges the sides' same-named files in declaration
// order at that wave's pairing, and a replay resolves to the same shape.
func rapidUnionInputs(t *testing.T) {
	aRepo, bRepo := uniq(t)+"a", uniq(t)+"b"
	mustRepo(t, aRepo)
	mustRepo(t, bRepo)
	pipe := uniq(t)
	mustPipeline(t, client.Pipeline{
		Name: pipe,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", "cp -r ${u}/* ${OUT}/"},
		},
		Input: &client.Input{Name: "u", Union: []client.Input{
			{Name: "a", Repo: aRepo, Glob: "/*"},
			{Name: "b", Repo: bRepo, Glob: "/*"},
		}},
	})
	cleanupPipeline(t, pipe)

	commitFiles(t, aRepo, "master", map[string]string{"f": "A0\n"})
	rapidWaitIdle(t, pipe)
	seedB := commitFiles(t, bRepo, "master", map[string]string{"f": "B0\n"})
	rapidWaitIdle(t, pipe)
	before := rapidJobIDs(t, pipe)

	a1 := replaceCommit(t, aRepo, "master", map[string]string{"f": "A1\n"})
	b1 := replaceCommit(t, bRepo, "master", map[string]string{"f": "B1\n"})
	jobs1 := rapidPairedJobs(t, pipe, before, 2, "first union burst")
	rapidAssertPairings(t, "first union burst", jobs1, "success",
		[]string{a1.ID, seedB.ID}, []string{a1.ID, b1.ID})
	rapidAssertAnchored(t, "first union burst", jobs1, []string{a1.ID, b1.ID})

	if got, err := c.GetFile(rapidJobWithSet(t, jobs1, []string{a1.ID, seedB.ID}).OutputCommit, "f"); err != nil || string(got) != "A1\nB0\n" {
		t.Fatalf("earlier union wave f = %q (%v), want %q (A1 merged with the seeded B head)", got, err, "A1\nB0\n")
	}
	if got, err := c.GetFile(rapidJobWithSet(t, jobs1, []string{a1.ID, b1.ID}).OutputCommit, "f"); err != nil || string(got) != "A1\nB1\n" {
		t.Fatalf("coherent union wave f = %q (%v), want %q (both fresh revisions, branch order)", got, err, "A1\nB1\n")
	}

	// Replay: identical shape, merged in declaration order each time.
	before = rapidJobIDs(t, pipe)
	a2 := replaceCommit(t, aRepo, "master", map[string]string{"f": "A2\n"})
	b2 := replaceCommit(t, bRepo, "master", map[string]string{"f": "B2\n"})
	jobs2 := rapidPairedJobs(t, pipe, before, 2, "second union burst")
	rapidAssertPairings(t, "second union burst", jobs2, "success",
		[]string{a2.ID, b1.ID}, []string{a2.ID, b2.ID})
	rapidAssertAnchored(t, "second union burst", jobs2, []string{a2.ID, b2.ID})
	if s1, s2 := rapidShape(jobs1, map[string]string{a1.ID: "c0", b1.ID: "c1"}),
		rapidShape(jobs2, map[string]string{a2.ID: "c0", b2.ID: "c1"}); s1 != s2 {
		t.Fatalf("replayed union burst pairing shape = %s, first burst = %s: rapid pairing is not deterministic", s2, s1)
	}
	if got, err := c.GetFile(rapidJobWithSet(t, jobs2, []string{a2.ID, b2.ID}).OutputCommit, "f"); err != nil || string(got) != "A2\nB2\n" {
		t.Fatalf("final union wave f = %q (%v), want %q", got, err, "A2\nB2\n")
	}
}

// rapidOneSideFails: a transform failure on one side's wave while the other
// side advances. The failed waves are recorded per trigger (each triggering
// commit anchored exactly once, no duplicate wave), the other side's commit
// still gets its own wave, and the failed side's next revision — with the
// bad input removed — runs successfully. A failure must not lose or merge a
// later wave.
func rapidOneSideFails(t *testing.T) {
	aRepo, bRepo := uniq(t)+"a", uniq(t)+"b"
	mustRepo(t, aRepo)
	mustRepo(t, bRepo)
	pipe := uniq(t)
	mustPipeline(t, client.Pipeline{
		Name: pipe,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd: []string{"sh", "-c",
				"if [ -f ${a}/bad ]; then echo refusing bad input >&2; exit 1; fi; cat ${a}/* ${b}/* >> ${OUT}/file"},
		},
		Input: &client.Input{Cross: []client.Input{
			{Name: "a", Repo: aRepo, Glob: "/*"},
			{Name: "b", Repo: bRepo, Glob: "/*"},
		}},
	})
	cleanupPipeline(t, pipe)

	commitFiles(t, aRepo, "master", map[string]string{"a0.txt": "A0\n"})
	rapidWaitIdle(t, pipe)
	seedB := commitFiles(t, bRepo, "master", map[string]string{"b0.txt": "B0\n"})
	rapidWaitIdle(t, pipe)
	before := rapidJobIDs(t, pipe)

	// The failing side advances first; the other side advances right after,
	// while the first wave is still queued or running.
	a1 := commitFiles(t, aRepo, "master", map[string]string{"bad": "boom\n"})
	b1 := commitFiles(t, bRepo, "master", map[string]string{"b1.txt": "B1\n"})

	jobs := rapidPairedJobs(t, pipe, before, 2, "failure burst")
	rapidAssertPairings(t, "failure burst", jobs, "failure",
		[]string{a1.ID, seedB.ID}, []string{a1.ID, b1.ID})
	rapidAssertAnchored(t, "failure burst", jobs, []string{a1.ID, b1.ID})
	for _, j := range jobs {
		if j.Reason == "" {
			t.Fatalf("failed wave %v has no reason; the failure must be recorded", j.InputCommits)
		}
	}

	// The failing side recovers: remove the bad file and add a good one.
	// The wave snapshot is taken before the finish fires the trigger.
	before = rapidJobIDs(t, pipe)
	cm, err := c.StartCommit(aRepo, "master", "")
	if err != nil {
		t.Fatalf("start recovery commit: %v", err)
	}
	if err := c.DeleteFile(cm.ID, "bad"); err != nil {
		t.Fatalf("delete bad file: %v", err)
	}
	if err := c.PutFile(cm.ID, "a2.txt", []byte("A2\n")); err != nil {
		t.Fatalf("put recovery file: %v", err)
	}
	a2, err := c.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish recovery commit: %v", err)
	}

	recovered := rapidPairedJobs(t, pipe, before, 1, "recovery burst")
	rapidAssertPairings(t, "recovery burst", recovered, "success", []string{a2.ID, b1.ID})
	rapidAssertAnchored(t, "recovery burst", recovered, []string{a2.ID})

	j := recovered[0]
	out, err := c.GetFile(j.OutputCommit, "file")
	if err != nil {
		t.Fatalf("read recovery output: %v", err)
	}
	for _, want := range []string{"A0\n", "A2\n", "B0\n", "B1\n"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("recovery output %q does not contain %q: the recovered side must pair with the advanced head", out, want)
		}
	}

	// The whole history: one anchored wave per triggering commit, and no
	// input set appears twice among the waves of the burst.
	rapidAssertAnchored(t, "failure and recovery bursts", append(jobs, recovered...),
		[]string{a1.ID, b1.ID, a2.ID})
}

// ---- rapid-pairing helpers ----

// rapidJobIDs snapshots the pipeline's current job ids. Bursts diff against
// it so assertions cover only the waves the burst created.
func rapidJobIDs(t *testing.T, pipeline string) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for _, j := range rapidJobsNow(t, pipeline) {
		ids[j.ID] = true
	}
	return ids
}

// rapidJobsNow lists the pipeline's jobs (newest first, the API's order).
func rapidJobsNow(t *testing.T, pipeline string) []client.Job {
	t.Helper()
	jobs, err := c.ListJobsFiltered(client.JobFilter{Pipeline: pipeline})
	if err != nil {
		t.Fatalf("list jobs of %s: %v", pipeline, err)
	}
	return jobs
}

// rapidWaitIdle waits until every job of the pipeline is terminal. The
// commit-finish handler records the triggered job before it returns, so the
// job set is final here; the wait is the terminal long-poll on each known
// job, never a poll for discovery or a fixed sleep.
func rapidWaitIdle(t *testing.T, pipeline string) {
	t.Helper()
	jobs := rapidJobsNow(t, pipeline)
	if len(jobs) == 0 {
		t.Fatalf("pipeline %s has no job after its commit", pipeline)
	}
	rapidAwaitTerminal(t, pipeline, jobs)
}

// rapidAwaitTerminal long-polls every job in the expected set to a terminal
// state, then requires the pipeline's job set to be exactly that set, all
// terminal. A new job appearing is an extra wave; a missing one is lost.
func rapidAwaitTerminal(t *testing.T, pipeline string, expected []client.Job) {
	t.Helper()
	want := map[string]bool{}
	for _, j := range expected {
		want[j.ID] = true
		if _, err := c.WaitJob(j.ID, 60*time.Second); err != nil {
			t.Fatalf("job %s (%v) did not settle: %v", j.ID, j.InputCommits, err)
		}
	}
	after := rapidJobsNow(t, pipeline)
	got := map[string]bool{}
	for _, j := range after {
		got[j.ID] = true
		if j.State == "running" || j.State == "queued" {
			t.Fatalf("job %s (%v) still %s after WaitJob", j.ID, j.InputCommits, j.State)
		}
	}
	if len(after) != len(expected) {
		t.Fatalf("job set of %s changed while waiting: %d jobs, want %d: %s",
			pipeline, len(after), len(expected), rapidDescribe(after))
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("job %s disappeared while waiting", id)
		}
	}
}

// rapidPairedJobs returns the waves a burst created and waits for them to
// settle. Commit records and their trigger-created job records are written
// before the commit-finish response returns, so the burst's job set is
// already final: more jobs is a duplicate wave, fewer is a lost wave — both
// fail immediately, not after a timeout.
func rapidPairedJobs(t *testing.T, pipeline string, before map[string]bool, wantNew int, what string) []client.Job {
	t.Helper()
	all := rapidJobsNow(t, pipeline)
	want := len(before) + wantNew
	if len(all) != want {
		kind := "lost wave"
		if len(all) > want {
			kind = "duplicate wave"
		}
		t.Fatalf("%s: %s: %d jobs, want %d: %s", what, kind, len(all), want, rapidDescribe(all))
	}
	var out []client.Job
	for _, j := range all {
		if !before[j.ID] {
			out = append(out, j)
		}
	}
	if len(out) != wantNew {
		t.Fatalf("%s: burst created %d waves, want %d: %s", what, len(out), wantNew, rapidDescribe(all))
	}
	rapidAwaitTerminal(t, pipeline, all)
	// the terminal records carry the final pairing and outcome
	out = nil
	for _, j := range rapidJobsNow(t, pipeline) {
		if !before[j.ID] {
			out = append(out, j)
		}
	}
	if len(out) != wantNew {
		t.Fatalf("%s: burst created %d waves, want %d after settling", what, len(out), wantNew)
	}
	return out
}

// rapidAssertPairings requires the burst's waves to be exactly the expected
// input sets in the expected state, with no input set repeated. Sets are
// compared unordered (a cross's side commits are also recorded in side
// order, but equality is a statement about the pairing, not its encoding).
func rapidAssertPairings(t *testing.T, what string, jobs []client.Job, wantState string, want ...[]string) {
	t.Helper()
	if len(jobs) != len(want) {
		t.Fatalf("%s: %d waves, want %d: %s", what, len(jobs), len(want), rapidDescribe(jobs))
	}
	seen := map[string]bool{}
	for _, j := range jobs {
		key := rapidSetKey(j.InputCommits)
		if seen[key] {
			t.Fatalf("%s: duplicate wave for input set %v: %s", what, j.InputCommits, rapidDescribe(jobs))
		}
		seen[key] = true
		if j.State != wantState {
			t.Fatalf("%s: wave %v state = %s (reason %q), want %s", what, j.InputCommits, j.State, j.Reason, wantState)
		}
	}
	for _, w := range want {
		if !seen[rapidSetKey(w)] {
			t.Fatalf("%s: no wave for input set %v: %s", what, w, rapidDescribe(jobs))
		}
	}
}

// rapidAssertAnchored asserts the contract duplicate suppression must not
// break: every triggering commit c has exactly one wave that contains c and
// no commit finished after c. A wave containing c alongside a later commit
// was triggered by that later commit (c was merely its other side's head);
// a burst's wave must also contain at least one of the burst's commits.
func rapidAssertAnchored(t *testing.T, what string, jobs []client.Job, finishOrder []string) {
	t.Helper()
	burst := map[string]bool{}
	for _, id := range finishOrder {
		burst[id] = true
	}
	for _, j := range jobs {
		found := false
		for _, id := range j.InputCommits {
			if burst[id] {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s: wave %v contains no commit of the burst: %s", what, j.InputCommits, rapidDescribe(jobs))
		}
	}
	for i, cm := range finishOrder {
		later := map[string]bool{}
		for _, id := range finishOrder[i+1:] {
			later[id] = true
		}
		anchors := 0
		for _, j := range jobs {
			if !rapidContains(j.InputCommits, cm) {
				continue
			}
			late := false
			for _, id := range j.InputCommits {
				if later[id] {
					late = true
					break
				}
			}
			if !late {
				anchors++
			}
		}
		if anchors != 1 {
			t.Fatalf("%s: triggering commit %s anchors %d waves, want exactly 1: %s",
				what, cm, anchors, rapidDescribe(jobs))
		}
	}
}

// rapidShape renders the burst's waves as position-independent labels:
// a commit of this burst is "cN" in finish order, anything else is "prev".
// Two identical bursts must produce the same shape (determinism).
func rapidShape(jobs []client.Job, burst map[string]string) string {
	parts := make([]string, 0, len(jobs))
	for _, j := range jobs {
		labels := make([]string, 0, len(j.InputCommits))
		for _, id := range j.InputCommits {
			if l, ok := burst[id]; ok {
				labels = append(labels, l)
			} else {
				labels = append(labels, "prev")
			}
		}
		sort.Strings(labels)
		parts = append(parts, strings.Join(labels, "+"))
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

// rapidJobFor returns the unique burst wave whose input set contains id.
func rapidJobFor(t *testing.T, jobs []client.Job, id string) client.Job {
	t.Helper()
	matches := rapidJobsContaining(jobs, id)
	if len(matches) != 1 {
		t.Fatalf("commit %s is consumed by %d waves, want exactly 1: %s", id, len(matches), rapidDescribe(jobs))
	}
	return matches[0]
}

// rapidJobWithSet returns the unique wave with exactly the given input set.
func rapidJobWithSet(t *testing.T, jobs []client.Job, ids []string) client.Job {
	t.Helper()
	key := rapidSetKey(ids)
	var found *client.Job
	for i := range jobs {
		if rapidSetKey(jobs[i].InputCommits) == key {
			if found != nil {
				t.Fatalf("input set %v has more than one wave: %s", ids, rapidDescribe(jobs))
			}
			found = &jobs[i]
		}
	}
	if found == nil {
		t.Fatalf("no wave for input set %v: %s", ids, rapidDescribe(jobs))
	}
	return *found
}

func rapidJobsContaining(jobs []client.Job, id string) []client.Job {
	var out []client.Job
	for _, j := range jobs {
		if rapidContains(j.InputCommits, id) {
			out = append(out, j)
		}
	}
	return out
}

func rapidContains(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

// rapidSetKey canonicalizes an input set for identity comparisons.
func rapidSetKey(ids []string) string {
	s := append([]string(nil), ids...)
	sort.Strings(s)
	return strings.Join(s, ",")
}

// rapidDescribe renders jobs for failure messages: input set, state, reason.
func rapidDescribe(jobs []client.Job) string {
	parts := make([]string, 0, len(jobs))
	for _, j := range jobs {
		parts = append(parts, fmt.Sprintf("%v=%s", j.InputCommits, j.State))
		if j.Reason != "" {
			parts[len(parts)-1] += fmt.Sprintf("/%q", j.Reason)
		}
	}
	sort.Strings(parts)
	return "[" + strings.Join(parts, " ") + "]"
}
