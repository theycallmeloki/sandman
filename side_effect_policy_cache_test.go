package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	cachepkg "sandman/internal/cache"
	datumplan "sandman/internal/datum"
	"sandman/internal/execution"
	"sandman/internal/store"
	"sandman/internal/worker"
)

func TestSideEffectPolicyUnsafeCombinationsRejectedStructured(t *testing.T) {
	hist := client.HistoricalSideEffectPolicy("replay-x")
	live := client.LiveSideEffectPolicy()
	cases := []struct {
		name   string
		base   client.SideEffectPolicy
		mutate func(*client.SideEffectPolicy)
		field  string
	}{
		{"historical egress", hist, func(p *client.SideEffectPolicy) { p.EgressEnabled = true }, "egressEnabled"},
		{"historical stats", hist, func(p *client.SideEffectPolicy) { p.StatsEnabled = true }, "statsEnabled"},
		{"historical downstream", hist, func(p *client.SideEffectPolicy) { p.DownstreamEnabled = true }, "downstreamEnabled"},
		{"historical health", hist, func(p *client.SideEffectPolicy) { p.PipelineStateMutationsEnabled = true }, "pipelineStateMutationsEnabled"},
		{"historical live dedup", hist, func(p *client.SideEffectPolicy) { p.DedupMode = client.DedupModeLive }, "dedupMode"},
		{"historical unknown dedup", hist, func(p *client.SideEffectPolicy) { p.DedupMode = "mystery" }, "dedupMode"},
		{"historical no isolated flag", hist, func(p *client.SideEffectPolicy) { p.OutputBranchIsolated = false }, "outputBranchIsolated"},
		{"historical empty branch", hist, func(p *client.SideEffectPolicy) { p.OutputBranch = " \t" }, "outputBranch"},
		{"historical wrong version", hist, func(p *client.SideEffectPolicy) { p.Version = 2 }, "version"},
		{"live isolated output", live, func(p *client.SideEffectPolicy) { p.OutputBranchIsolated = true }, "outputBranchIsolated"},
		{"live output branch", live, func(p *client.SideEffectPolicy) { p.OutputBranch = "replay-x" }, "outputBranch"},
		{"live isolated dedup", live, func(p *client.SideEffectPolicy) { p.DedupMode = client.DedupModeIsolated }, "dedupMode"},
		{"live unknown dedup", live, func(p *client.SideEffectPolicy) { p.DedupMode = "" }, "dedupMode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.base
			tc.mutate(&p)
			err := p.Validate()
			if err == nil {
				t.Fatalf("invalid policy validated: %+v", p)
			}
			var mismatch *client.SideEffectPolicyMismatchError
			if !errors.As(err, &mismatch) {
				t.Fatalf("error = %T %v, want structured policy mismatch", err, err)
			}
			if mismatch.Field != tc.field {
				t.Fatalf("mismatch field = %q, want %q (%v)", mismatch.Field, tc.field, err)
			}
			raw, jerr := json.Marshal(mismatch)
			if jerr != nil {
				t.Fatalf("marshal mismatch: %v", jerr)
			}
			var body map[string]string
			if jerr := json.Unmarshal(raw, &body); jerr != nil {
				t.Fatalf("unmarshal mismatch: %v", jerr)
			}
			if body["field"] != tc.field {
				t.Fatalf("structured error JSON = %s", raw)
			}
			if _, ok := body["got"]; !ok {
				t.Fatalf("structured error JSON missing got: %s", raw)
			}
			if _, ok := body["want"]; !ok {
				t.Fatalf("structured error JSON missing want: %s", raw)
			}
		})
	}

	// Fail-closed enforcement helpers never authorize a side effect for an
	// invalid policy, even when the individual booleans say enabled.
	badLive := client.LiveSideEffectPolicy()
	badLive.OutputBranchIsolated = true
	if badLive.AllowsEgress() || badLive.AllowsStats() || badLive.AllowsDownstream() ||
		badLive.AllowsPipelineStateMutations() || badLive.UsesLiveDedup() || badLive.UsesIsolatedDedup() {
		t.Fatalf("invalid live policy authorized a side effect: %+v", badLive)
	}
	if !live.AllowsEgress() || !live.AllowsStats() || !live.AllowsDownstream() ||
		!live.AllowsPipelineStateMutations() || !live.UsesLiveDedup() || live.UsesIsolatedDedup() {
		t.Fatalf("live policy helpers = %+v", live)
	}
	if hist.AllowsEgress() || hist.AllowsStats() || hist.AllowsDownstream() ||
		hist.AllowsPipelineStateMutations() || !hist.UsesIsolatedDedup() || hist.UsesLiveDedup() {
		t.Fatalf("historical policy helpers = %+v", hist)
	}
}

func TestHistoricalPolicyLineageAndNamespaceCannotRedirectToLive(t *testing.T) {
	// A legacy replay record that omitted replayBranch cannot be redirected
	// to the live branch by a tampered persisted policy.
	replayPolicy := client.HistoricalSideEffectPolicy(defaultBranch)
	replayRec := &jobRec{
		ID: "replay-job", Pipeline: "p", State: stateQueued,
		ReplayOf: "orig-1", ReplayMode: client.ReplayModeFull,
		SideEffects: &replayPolicy,
	}
	_, err := resolveJobSideEffectPolicy(replayRec, pipelineRec{Pipeline: client.Pipeline{Name: "p", OutputBranch: defaultBranch}})
	var mismatch *client.SideEffectPolicyMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("replay policy error = %v, want structured mismatch", err)
	}
	if mismatch.Field != "outputBranch" || mismatch.Want != replayBranchFor("orig-1") {
		t.Fatalf("replay policy mismatch = %+v, want outputBranch replay-orig-1", mismatch)
	}

	// A backfill record's destination is authoritative even if the dispatch
	// pipeline snapshot was also tampered to the policy's live branch.
	bfPolicy := client.HistoricalSideEffectPolicy(defaultBranch)
	bfRec := &jobRec{
		ID: "bf-job", Pipeline: "p", State: stateQueued,
		BackfillID: "bf-1", BackfillDestinationBranch: "backfill",
		SideEffects: &bfPolicy,
	}
	_, err = resolveJobSideEffectPolicy(bfRec, pipelineRec{Pipeline: client.Pipeline{Name: "p", OutputBranch: defaultBranch}})
	mismatch = nil
	if !errors.As(err, &mismatch) || mismatch.Field != "outputBranch" || mismatch.Want != "backfill" {
		t.Fatalf("backfill policy error = %v, want outputBranch backfill mismatch", err)
	}

	// Isolated and normal branches must be distinct.
	if err := validateHistoricalPolicyForOutput(client.HistoricalSideEffectPolicy(defaultBranch), defaultBranch, defaultBranch); err == nil {
		t.Fatal("historical policy targeting the normal output branch validated")
	} else if mismatch := new(client.SideEffectPolicyMismatchError); !errors.As(err, &mismatch) || mismatch.Field != "outputBranch" {
		t.Fatalf("same-branch policy error = %v", err)
	}

	// A historical record with an inconsistent plan cache policy still routes
	// to its isolated namespace, never the live table.
	badPlanRec := &jobRec{
		ID: "plan-hist", Pipeline: "p", ReplayOf: "orig-2",
		ExecutionPlan: &execution.Plan{
			Mode:        execution.ModeReplay,
			CachePolicy: execution.CachePolicy{Mode: execution.CachePolicyLive},
		},
	}
	if ns := dedupNamespaceForJob(badPlanRec); ns != "replay-orig-2" {
		t.Fatalf("inconsistent historical plan namespace = %q, want isolated replay-orig-2", ns)
	}
	// Malicious "."/".." components cannot escape the replay-dedup root.
	d := &daemon{state: t.TempDir()}
	path := d.dedupNamespacePath("..", "..")
	rel, rerr := filepath.Rel(d.replayDedupDir(), path)
	if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("cache namespace path %q escapes replay-dedup root %q (rel=%q, err=%v)", path, d.replayDedupDir(), rel, rerr)
	}
	if sanitizeCacheNamespace("..") == ".." || sanitizeCacheNamespace(".") == "." {
		t.Fatalf("traversal namespace survived sanitization: %q %q", sanitizeCacheNamespace(".."), sanitizeCacheNamespace("."))
	}
}

func TestHistoricalDedupSkipRequiresCompleteIdentityAndAvailableBlobs(t *testing.T) {
	base := client.ExecutionIdentity{
		PipelineVersion:     2,
		SpecCommit:          "spec-2",
		TransformHash:       "transform-hash",
		ImageDigest:         "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ExecutionConfigHash: "config-hash",
	}
	if !base.Complete() {
		t.Fatalf("base identity incomplete: %+v", base)
	}
	st := datumState{Hash: "h1", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: "blob"}}}
	st.SetExecutionIdentity(base)
	dedup := map[string]datumState{"d1": st}
	dt := datum{ID: "d1", Hash: "h1"}
	if !datumplan.HistoricalHit(dedup, false, dt, base) {
		t.Fatal("complete matching identity did not hit historical cache")
	}

	incomplete := []struct {
		name   string
		mutate func(*client.ExecutionIdentity)
	}{
		{"pipelineVersion", func(id *client.ExecutionIdentity) { id.PipelineVersion = 0 }},
		{"specCommit", func(id *client.ExecutionIdentity) { id.SpecCommit = "" }},
		{"transformHash", func(id *client.ExecutionIdentity) { id.TransformHash = "" }},
		{"imageDigest", func(id *client.ExecutionIdentity) { id.ImageDigest = "" }},
		{"execConfigHash", func(id *client.ExecutionIdentity) { id.ExecutionConfigHash = "" }},
	}
	for _, tc := range incomplete {
		t.Run("incomplete-"+tc.name, func(t *testing.T) {
			want := base
			tc.mutate(&want)
			if want.Complete() {
				t.Fatalf("%s still reports complete", tc.name)
			}
			if datumplan.HistoricalHit(dedup, false, dt, want) {
				t.Fatalf("incomplete requested identity hit cache: %+v", want)
			}
			entry := datumState{Hash: "h1", Outcome: stateSuccess}
			entry.SetExecutionIdentity(want)
			if datumplan.HistoricalHit(map[string]datumState{"d1": entry}, false, dt, base) {
				t.Fatalf("incomplete cached identity hit complete request: %+v", want)
			}
			if datumplan.HistoricalHit(map[string]datumState{"d1": entry}, false, dt, want) {
				t.Fatalf("incomplete matching identities hit cache: %+v", want)
			}
		})
	}
	if datumplan.HistoricalHit(dedup, true, dt, base) {
		t.Fatal("reprocess used historical cache")
	}
	if datumplan.HistoricalHit(dedup, false, datum{ID: "d1", Hash: "h2"}, base) {
		t.Fatal("changed datum content used historical cache")
	}
	failed := st
	failed.Outcome = stateFailed
	if datumplan.HistoricalHit(map[string]datumState{"d1": failed}, false, dt, base) {
		t.Fatal("failed cache entry used historical cache")
	}

	// A cache entry whose output blob was evicted/removed is no longer usable.
	d, store, _ := ibNewDaemon(t)
	blob, err := store.WriteBlob([]byte("cached-output"))
	if err != nil {
		t.Fatal(err)
	}
	entry := datumState{Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: blob}}}
	if !d.historicalCacheEntryAvailable(entry) {
		t.Fatal("existing cached blob reported unavailable")
	}
	if err := os.Remove(store.ObjectPath(blob)); err != nil {
		t.Fatal(err)
	}
	if d.historicalCacheEntryAvailable(entry) {
		t.Fatal("evicted cached blob reported available")
	}
	if d.historicalCacheEntryAvailable(datumState{Files: []fileRef{{Path: "out.txt"}}}) {
		t.Fatal("hashless cache file ref reported available")
	}
	if (&daemon{}).historicalCacheEntryAvailable(datumState{}) {
		t.Fatal("storeless cache availability check passed")
	}

	// Isolated dedup routing is fail-closed for invalid/historical policies.
	hist := client.HistoricalSideEffectPolicy("replay-j")
	jx := &jobExec{id: "hist-job", sideEffects: &hist}
	if ns := jx.dedupTableNamespace(); ns == "" || ns == "replay-j" {
		t.Fatalf("historical jx without namespace = %q, want isolated fallback", ns)
	}
	bad := hist
	bad.EgressEnabled = true
	jxBad := &jobExec{id: "bad-job", sideEffects: &bad}
	if ns := jxBad.dedupTableNamespace(); ns == "" {
		t.Fatal("invalid historical policy fell back to live dedup table")
	}
	live := client.LiveSideEffectPolicy()
	jxLive := &jobExec{id: "live-job", sideEffects: &live}
	if ns := jxLive.dedupTableNamespace(); ns != "" {
		t.Fatalf("live job dedup namespace = %q, want live table", ns)
	}
}

func TestExecutionIdentityConfigCoversCoefficientAndPlacement(t *testing.T) {
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:        "config-pipe",
			Transform:   &client.Transform{Image: "alpine:3.21", Cmd: []string{"true"}},
			Input:       &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
			Parallelism: &client.Parallelism{Constant: 2},
		},
		Version: 1, SpecCommit: "spec-1",
	}
	digest := reproDigest
	rec := &jobRec{
		ID: "config-job", Pipeline: pl.Pipeline.Name, Version: 1, SpecCommit: "spec-1",
		Transform: pl.Pipeline.Transform, Image: "alpine:3.21", ImageDigest: &digest,
	}
	base := computeJobExecutionIdentity(pl, rec)
	same := pl
	same.Pipeline.Parallelism = &client.Parallelism{Constant: 2}
	if got := computeJobExecutionIdentity(same, rec); got.Key() != base.Key() {
		t.Fatalf("equivalent constant parallelism changed identity key: %s vs %s", got.Key(), base.Key())
	}
	coef := pl
	coef.Pipeline.Parallelism = &client.Parallelism{Coefficient: 0.5}
	if got := computeJobExecutionIdentity(coef, rec); got.Key() == base.Key() {
		t.Fatal("parallelism coefficient change did not change identity key")
	}
	placed := pl
	placed.Pipeline.Placement = "gpu-pool"
	if got := computeJobExecutionIdentity(placed, rec); got.Key() == base.Key() {
		t.Fatal("placement change did not change identity key")
	}
	queue := pl
	queue.Pipeline.MaxQueueSize = 7
	if got := computeJobExecutionIdentity(queue, rec); got.Key() == base.Key() {
		t.Fatal("maxQueueSize change did not change identity key")
	}
	chunk := pl
	chunk.Pipeline.ChunkSpec = &client.ChunkSpec{SizeBytes: 512}
	if got := computeJobExecutionIdentity(chunk, rec); got.Key() == base.Key() {
		t.Fatal("chunkSpec change did not change identity key")
	}
	autoscale := pl
	autoscale.Pipeline.Autoscaling = true
	if got := computeJobExecutionIdentity(autoscale, rec); got.Key() == base.Key() {
		t.Fatal("autoscaling change did not change identity key")
	}
}

func TestBackfillPlannerTreatsMissingCacheBlobAsMiss(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	pl := pipelineRec{
		State: stateRunning, Version: 1, SpecCommit: "spec-1",
		Pipeline: client.Pipeline{
			Name:      "bf-cache-pipe",
			Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "true"}},
			Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
		},
	}
	digest := reproDigest
	rec, err := newJobRecForMode(pl, []client.Commit{{ID: "c1", Repo: "in", Branch: "master"}},
		"bf-cache-job", execution.ModeBackfill, jobPlanOptions{
			ImageDigest: &digest, OutputBranch: "backfill", BackfillID: "bf-cache",
		})
	if err != nil {
		t.Fatalf("build backfill job: %v", err)
	}
	rec.BackfillID = "bf-cache"
	rec.BackfillDestinationBranch = "backfill"
	rec.ImageDigest = &digest
	dispatchPl := pl
	dispatchPl.Pipeline.OutputBranch = "backfill"
	identity := computeJobExecutionIdentity(dispatchPl, rec)
	if !identity.Complete() {
		t.Fatalf("backfill identity incomplete: %+v", identity)
	}
	stored, err := st.WriteBlob([]byte("cached-backfill-output"))
	if err != nil {
		t.Fatal(err)
	}
	entry := datumState{Hash: "h1", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: stored}}}
	entry.SetExecutionIdentity(identity)
	ns := dedupNamespaceForJob(rec)
	if ns != "backfill-bf-cache" {
		t.Fatalf("backfill cache namespace = %q", ns)
	}
	if err := d.saveDedupNamespace(pl.Pipeline.Name, ns, map[string]datumState{"d1": entry}); err != nil {
		t.Fatal(err)
	}
	inputs := &preparedJobInputs{
		Sides:  []client.Input{{Name: "in"}},
		Views:  map[string]map[string]store.ViewEntry{},
		Datums: []datum{{ID: "d1", Hash: "h1"}},
	}
	planner := daemonJobDedupPlanner{d: d}
	plan := planner.Plan(dispatchPl, rec, inputs)
	if plan.Err != nil {
		t.Fatalf("backfill plan: %v", plan.Err)
	}
	if len(plan.Todo) != 0 || !plan.Skipped["d1"] {
		t.Fatalf("available cache entry did not skip datum: todo=%v skipped=%v", plan.Todo, plan.Skipped)
	}

	// Evict the referenced blob: the cache entry must be a miss and the
	// datum reprocessed, never merged from missing bytes.
	if err := os.Remove(st.ObjectPath(stored)); err != nil {
		t.Fatal(err)
	}
	plan = planner.Plan(dispatchPl, rec, inputs)
	if plan.Err != nil {
		t.Fatalf("backfill plan after eviction: %v", plan.Err)
	}
	if len(plan.Todo) != 1 || plan.Todo[0].ID != "d1" || plan.Skipped["d1"] {
		t.Fatalf("evicted cache entry was not a miss: todo=%v skipped=%v", plan.Todo, plan.Skipped)
	}
}

func TestHistoricalExecHealthMutationsFailClosed(t *testing.T) {
	d, _, _ := ibNewDaemon(t)
	pl := pipelineRec{Pipeline: client.Pipeline{Name: "health-pipe"}, State: stateRunning}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatal(err)
	}
	hist := client.HistoricalSideEffectPolicy("replay-health")
	jxHist := &jobExec{pl: pl, sideEffects: &hist}
	if jxHist.mayMutatePipelineState() {
		t.Fatal("historical job may mutate pipeline state")
	}
	d.markPipelineCrashedForExec(jxHist, "host unreachable")
	got, err := d.loadPipeline(pl.Pipeline.Name)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != stateRunning || got.Reason != "" {
		t.Fatalf("historical crash mutated live pipeline: %q/%q", got.State, got.Reason)
	}

	bad := client.LiveSideEffectPolicy()
	bad.OutputBranchIsolated = true
	jxBad := &jobExec{pl: pl, sideEffects: &bad}
	d.markPipelineCrashedForExec(jxBad, "invalid policy")
	got, err = d.loadPipeline(pl.Pipeline.Name)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != stateRunning {
		t.Fatalf("invalid policy mutated live pipeline: %q/%q", got.State, got.Reason)
	}

	live := client.LiveSideEffectPolicy()
	jxLive := &jobExec{pl: pl, sideEffects: &live}
	d.markPipelineCrashedForExec(jxLive, "host unreachable")
	got, err = d.loadPipeline(pl.Pipeline.Name)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != stateCrashed || !strings.Contains(got.Reason, "host unreachable") {
		t.Fatalf("live crash did not mutate live pipeline: %q/%q", got.State, got.Reason)
	}

	histRec := &jobRec{ID: "h", Pipeline: "health-pipe", ReplayOf: "orig", SideEffects: &hist}
	if jobCanMutatePipelineState(histRec) {
		t.Fatal("historical record may mutate pipeline state")
	}
	liveRec := &jobRec{ID: "l", Pipeline: "health-pipe"}
	if !jobCanMutatePipelineState(liveRec) {
		t.Fatal("legacy live record lost pipeline-state mutation permission")
	}
}

func TestPublicationPolicyEnforcesHistoricalIsolation(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("pubrepo"); err != nil {
		t.Fatal(err)
	}
	policy := client.HistoricalSideEffectPolicy("replay-pub")
	cm, err := d.publishCommit(&commitPublication{
		Repo: "pubrepo", Branch: policy.OutputBranch, Description: "historical output",
		Notify: true, Policy: &policy,
		Write: func(id string) error { return st.OverwriteFile(id, "out.txt", []byte("x")) },
	})
	if err != nil {
		t.Fatalf("historical publication: %v", err)
	}
	rec, ok := d.loadCommitDelivery(publicationKey("pubrepo", policy.OutputBranch, cm.ID))
	if !ok {
		t.Fatal("historical publication has no delivery record")
	}
	if rec.Notify {
		t.Fatalf("historical publication recorded a downstream wave: %+v", rec)
	}
	if got := st.HeadCommit("pubrepo", policy.OutputBranch); got != cm.ID {
		t.Fatalf("historical branch head = %q, want %q", got, cm.ID)
	}

	// A historical policy cannot publish to the live/normal branch.
	liveHead := st.HeadCommit("pubrepo", defaultBranch)
	_, err = d.publishCommit(&commitPublication{
		Repo: "pubrepo", Branch: defaultBranch, Notify: true, Policy: &policy,
	})
	var mismatch *client.SideEffectPolicyMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("historical live-branch publication error = %v, want structured mismatch", err)
	}
	if mismatch.Field != "outputBranch" || mismatch.Want != policy.OutputBranch {
		t.Fatalf("publication mismatch = %+v", mismatch)
	}
	if got := st.HeadCommit("pubrepo", defaultBranch); got != liveHead {
		t.Fatalf("refused publication moved live branch head: %q -> %q", liveHead, got)
	}

	// An invalid policy refuses publication entirely.
	bad := policy
	bad.EgressEnabled = true
	if _, err := d.publishCommit(&commitPublication{Repo: "pubrepo", Branch: policy.OutputBranch, Policy: &bad}); err == nil ||
		!strings.Contains(err.Error(), "side-effect policy mismatch") {
		t.Fatalf("invalid policy publication error = %v", err)
	}

	// A normal live policy preserves the downstream processing wave.
	live := client.LiveSideEffectPolicy()
	liveCommit, err := d.publishCommit(&commitPublication{
		Repo: "pubrepo", Branch: defaultBranch, Description: "live output",
		Notify: true, Policy: &live,
	})
	if err != nil {
		t.Fatalf("live policy publication: %v", err)
	}
	liveRec, ok := d.loadCommitDelivery(publicationKey("pubrepo", defaultBranch, liveCommit.ID))
	if !ok || !liveRec.Notify {
		t.Fatalf("live publication delivery = %+v (ok=%v), want notify=true", liveRec, ok)
	}
}

func TestHistoricalCacheRetentionEvictionAndRestartSafety(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("cache-repo"); err != nil {
		t.Fatal(err)
	}
	histBytes := []byte("historical-output")
	sum := sha256.Sum256(histBytes)
	histHash := hex.EncodeToString(sum[:])
	ibCommit(t, st, "cache-repo", "master", map[string]string{"out.txt": string(histBytes)})

	live := map[string]datumState{
		"d1": {Hash: "h1", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: histHash}}},
	}
	hist := map[string]datumState{
		"d1": {Hash: "h1", Outcome: stateSuccess, Files: []fileRef{{Path: "out.txt", Hash: histHash}}},
	}
	if err := d.saveDedup("pipe", live); err != nil {
		t.Fatal(err)
	}
	if err := d.saveDedupNamespace("pipe", "replay-orig-1", hist); err != nil {
		t.Fatal(err)
	}
	livePath := d.dedupPath("pipe")
	histPath := d.dedupNamespacePath("pipe", "replay-orig-1")
	if livePath == histPath {
		t.Fatalf("historical cache path collides with live dedup path: %s", histPath)
	}
	liveBefore, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatal(err)
	}
	histBefore, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatal(err)
	}

	// Retention/GC preserves the isolated replay cache and its referenced
	// commit blob, and never modifies the live dedup table.
	d.jobRetention = time.Hour
	d.jobViewRetention = time.Hour
	apply, err := d.applyRetention(true, time.Now().UTC())
	if err != nil {
		t.Fatalf("retention apply: %v", err)
	}
	if !apply.Applied || len(apply.Errors) != 0 {
		t.Fatalf("retention apply = %+v", apply)
	}
	histAfter, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatalf("retention removed replay cache: %v", err)
	}
	if !bytes.Equal(histBefore, histAfter) {
		t.Fatalf("retention changed replay cache:\nbefore=%s\nafter=%s", histBefore, histAfter)
	}
	liveAfter, err := os.ReadFile(livePath)
	if err != nil || !bytes.Equal(liveBefore, liveAfter) {
		t.Fatalf("retention changed live dedup: err=%v live=%s", err, liveAfter)
	}
	if got, err := st.GetFile(ibHead(t, st, "cache-repo", "master"), "out.txt"); err != nil || string(got) != string(histBytes) {
		t.Fatalf("retention removed cache-referenced blob: %q, %v", got, err)
	}

	// Cache eviction (removed namespace) and torn cache content both fail
	// open to a cache miss: reprocessing, never stale bytes or live mixing.
	if err := os.Remove(histPath); err != nil {
		t.Fatal(err)
	}
	if got := d.loadDedupNamespace("pipe", "replay-orig-1"); len(got) != 0 {
		t.Fatalf("evicted replay namespace loaded stale entries: %+v", got)
	}
	if datumplan.HistoricalHit(d.loadDedupNamespace("pipe", "replay-orig-1"), false, datum{ID: "d1", Hash: "h1"},
		client.ExecutionIdentity{PipelineVersion: 1, SpecCommit: "s", TransformHash: "t", ImageDigest: "sha256:" + strings.Repeat("a", 64), ExecutionConfigHash: "c"}) {
		t.Fatal("evicted cache entry produced a skip")
	}
	if err := os.WriteFile(histPath, []byte(`{"d1":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := d.loadDedupNamespace("pipe", "replay-orig-1"); len(got) != 0 {
		t.Fatalf("torn replay namespace served entries: %+v", got)
	}
	liveAfterTorn, err := os.ReadFile(livePath)
	if err != nil || !bytes.Equal(liveBefore, liveAfterTorn) {
		t.Fatalf("torn replay cache changed live dedup: err=%v live=%s", err, liveAfterTorn)
	}

	// Restore/restart: a fresh daemon reads a re-established namespace and
	// still sees the untouched live table.
	if err := d.saveDedupNamespace("pipe", "replay-orig-1", hist); err != nil {
		t.Fatal(err)
	}
	d2 := &daemon{state: d.state, name: "restarted", store: st, running: map[string]*runningJob{}}
	if got := d2.loadDedupNamespace("pipe", "replay-orig-1"); got["d1"].Files[0].Hash != histHash {
		t.Fatalf("restored replay namespace after restart = %+v", got)
	}
	if got := d2.loadDedup("pipe"); got["d1"].Files[0].Hash != histHash {
		t.Fatalf("live dedup after restart = %+v", got)
	}
}

func ibHead(t *testing.T, st interface{ HeadCommit(string, string) string }, repo, branch string) string {
	t.Helper()
	head := st.HeadCommit(repo, branch)
	if head == "" {
		t.Fatalf("no head for %s@%s", repo, branch)
	}
	return head
}

func TestWorkerCacheEvictionRestoreAndRevisionSafety(t *testing.T) {
	now := time.Unix(5000, 0)
	dir := t.TempDir()
	c, err := cachepkg.Open(cachepkg.Config{
		Dir: dir, MaxBytes: 6, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	rev1 := []byte("rev1xx")
	rev2 := []byte("rev2yy")
	d1, d2 := cachepkg.Digest(rev1), cachepkg.Digest(rev2)
	if len(rev1) > 6 || len(rev2) > 6 || d1 == d2 {
		t.Fatal("bad cache fixtures")
	}
	if stored, err := c.Put(d1, rev1); err != nil || !stored {
		t.Fatalf("put rev1 = %v, %v", stored, err)
	}
	now = now.Add(time.Second)
	if stored, err := c.Put(d2, rev2); err != nil || !stored {
		t.Fatalf("put rev2 = %v, %v", stored, err)
	}
	// Only one 6-byte entry fits: rev1 is evicted, never served stale.
	if _, ok := c.Get(d1); ok {
		t.Fatal("evicted revision 1 served from cache")
	}
	if got, ok := c.Get(d2); !ok || !bytes.Equal(got, rev2) {
		t.Fatalf("revision 2 cache = %q, %v", got, ok)
	}

	// A stale control-plane hint sends a digest-only reference for evicted
	// rev1; the worker returns a miss (never bytes), and the full shipment
	// restores the entry with exact content.
	staleReq := execution.ExecRequest{
		Cname: "evicted-rev1-ref",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "in.txt", Digest: d1, CacheRef: true}}}},
	}
	miss := worker.Executor{Name: "worker-evic", Cache: c}.Run(context.Background(), staleReq, nil)
	if len(miss.MissingInputs) != 1 || miss.MissingInputs[0] != d1 || len(miss.Outputs) != 0 {
		t.Fatalf("evicted cache ref result = %+v, want miss %s", miss, d1)
	}
	fullReq := execution.ExecRequest{
		Cname: "restore-rev1",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "in.txt", Data: rev1, Digest: d1}}}},
	}
	full := worker.Executor{Name: "worker-evic", Cache: c}.Run(context.Background(), fullReq, nil)
	if full.Error != "" || full.PrimaryCode != 0 || len(full.Outputs) != 1 || !bytes.Equal(full.Outputs[0].Data, rev1) {
		t.Fatalf("restore rev1 = %+v", full)
	}
	if got, ok := c.Get(d1); !ok || !bytes.Equal(got, rev1) {
		t.Fatalf("restored rev1 cache = %q, %v", got, ok)
	}
	if _, ok := c.Get(d2); ok {
		t.Fatal("restoring rev1 exceeded cache limit without evicting rev2")
	}
}
