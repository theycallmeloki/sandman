package main

// ADR contract tests for docs/adr/0001-input-binding-late-binding-replay.md
// bindings freeze at request creation with watched branch identity, explicit
// empty is final, replay uses recorded identity without
// mutating the original manifest. These exercise the documented contract
// directly without a daemon process or root privileges.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	datumplan "sandman/internal/datum"
	"sandman/internal/store"
)

const adrReplayDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func adrNewDaemon(t *testing.T) (*daemon, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	d := &daemon{
		state:   dir,
		name:    "adr",
		store:   st,
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	return d, st
}

func adrCommit(t *testing.T, st *store.Store, repo, branch string, files map[string]string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	for p, content := range files {
		if err := st.OverwriteFile(cm.ID, p, []byte(content)); err != nil {
			t.Fatalf("write %s in %s: %v", p, repo, err)
		}
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish commit %s@%s: %v", repo, branch, err)
	}
	return fin
}

// TestADRInputBindingFreezesRequestAndRetargetIdentity checks the ADR's
// bind-once rule, final empty side, invalid-binding failures, and watched
// branch identity across a retarget.
func TestADRInputBindingFreezesRequestAndRetargetIdentity(t *testing.T) {
	d, st := adrNewDaemon(t)
	for _, repo := range []string{"a", "b", "ds"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	a1 := adrCommit(t, st, "a", "master", map[string]string{"a.txt": "A1"})
	b1 := adrCommit(t, st, "b", "master", map[string]string{"b.txt": "B1"})
	a2 := adrCommit(t, st, "a", "master", map[string]string{"a.txt": "A2"})
	b2 := adrCommit(t, st, "b", "master", map[string]string{"b.txt": "B2"})

	in := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
	}}
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "adr-cross",
			Transform: &client.Transform{Image: "alpine"},
			Input:     in,
		},
		State:   stateRunning,
		Version: 1,
	}
	heads := []client.Commit{
		{ID: a1.ID, Repo: "a", Branch: "master"},
		{ID: b1.ID, Repo: "b", Branch: "master"},
	}
	rec := newJobRec(pl, heads, "adr-cross-job")
	if rec.InputBindingVersion != inputBindingsVersion {
		t.Fatalf("binding version = %d, want %d", rec.InputBindingVersion, inputBindingsVersion)
	}
	if len(rec.InputBindings) != 2 {
		t.Fatalf("bindings = %+v, want one per leaf", rec.InputBindings)
	}
	for i, want := range []struct {
		key, repo, branch, commit string
	}{
		{"a", "a", "master", a1.ID},
		{"b", "b", "master", b1.ID},
	} {
		b := rec.InputBindings[i]
		if b.Key != want.key || b.Repo != want.repo || b.Branch != want.branch || b.Commit != want.commit {
			t.Fatalf("binding[%d] = %+v, want %+v", i, b, want)
		}
	}
	frozen := append([]inputBinding(nil), rec.InputBindings...)

	// Later branch movement and mutation of the caller's pairing slice do
	// not change the durable request or its materialization.
	heads[0].ID = a2.ID
	heads[1].ID = b2.ID
	if !reflect.DeepEqual(rec.InputBindings, frozen) {
		t.Fatalf("binding changed after branch movement: %+v, want %+v", rec.InputBindings, frozen)
	}
	got, err := d.requestHeads(rec)
	if err != nil {
		t.Fatalf("requestHeads: %v", err)
	}
	if len(got) != 2 || got[0].ID != a1.ID || got[1].ID != b1.ID {
		t.Fatalf("requestHeads = %+v, want frozen %s/%s, not later %s/%s", got, a1.ID, b1.ID, a2.ID, b2.ID)
	}

	// An explicitly empty side at request creation stays empty even after
	// the watched branch gains a head: it is not a late-binding state.
	empty := newJobRec(pl, []client.Commit{
		{ID: a1.ID, Repo: "a", Branch: "master"},
		{}, // no finished head for side b at creation
	}, "adr-empty-job")
	eh, err := d.requestHeads(empty)
	if err != nil {
		t.Fatalf("requestHeads empty side: %v", err)
	}
	if len(eh) != 2 || eh[0].ID != a1.ID || eh[1].ID != "" ||
		eh[1].Repo != "b" || eh[1].Branch != "master" {
		t.Fatalf("empty binding materialized = %+v, want [%s, empty b/master] despite head %s", eh, a1.ID, b2.ID)
	}

	// Missing or watched-identity-mismatched bindings are explicit request
	// errors, never cues to read current heads.
	missing := *rec
	missing.InputBindings = append([]inputBinding(nil), frozen[:1]...)
	if _, err := d.requestHeads(&missing); err == nil {
		t.Fatal("requestHeads accepted a record missing one leaf binding")
	}
	mismatch := *rec
	mismatch.InputBindings = append([]inputBinding(nil), frozen...)
	mismatch.InputBindings[0].Branch = "other"
	if _, err := d.requestHeads(&mismatch); err == nil || !strings.Contains(err.Error(), "watches") {
		t.Fatalf("watched-identity mismatch err = %v, want explicit binding error", err)
	}

	// Retarget identity: the commit was created on staging and promoted to
	// production; the binding records the watched production branch, not
	// the commit's origin branch, and later production movement cannot
	// replace the bound commit.
	stg := adrCommit(t, st, "ds", "staging", map[string]string{"data.txt": "staging-v1"})
	if _, err := st.RetargetBranch("ds", "production", stg.ID); err != nil {
		t.Fatalf("retarget production: %v", err)
	}
	prod2 := adrCommit(t, st, "ds", "production", map[string]string{"data.txt": "production-v2"})
	origin, err := st.LoadCommitByID(stg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if origin.Branch != "staging" {
		t.Fatalf("retarget rewrote commit origin branch = %q, want staging", origin.Branch)
	}
	retargetPl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "adr-retarget",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Name: "ds", Repo: "ds", Branch: "production", Glob: "/*"},
		},
		State:   stateRunning,
		Version: 1,
	}
	retargetRec := newJobRec(retargetPl, []client.Commit{
		{ID: stg.ID, Repo: "ds", Branch: "production"},
	}, "adr-retarget-job")
	if len(retargetRec.InputBindings) != 1 {
		t.Fatalf("retarget bindings = %+v", retargetRec.InputBindings)
	}
	rb := retargetRec.InputBindings[0]
	if rb.Repo != "ds" || rb.Branch != "production" || rb.Commit != stg.ID {
		t.Fatalf("retarget binding = %+v, want ds/production@%s (not empty, not origin staging, not %s)",
			rb, stg.ID, prod2.ID)
	}
	rh, err := d.requestHeads(retargetRec)
	if err != nil {
		t.Fatalf("retarget requestHeads: %v", err)
	}
	if len(rh) != 1 || rh[0].ID != stg.ID || rh[0].Repo != "ds" || rh[0].Branch != "production" {
		t.Fatalf("retarget materialized = %+v, want exact ds/production@%s", rh, stg.ID)
	}
}

// TestADRReplayPinsRecordedIdentityAndPreservesOriginalManifest checks the
// ADR's replay identity rules and additive manifest lineage: replay uses
// the recorded bindings, archived exact pipeline version, and pinned image
// digest; the original manifest stays byte-identical while the new job's
// manifest records lineage and attempts.
func TestADRReplayPinsRecordedIdentityAndPreservesOriginalManifest(t *testing.T) {
	d, st := adrNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	c1 := adrCommit(t, st, "in", "master", map[string]string{"a.txt": "v1"})

	p := client.Pipeline{
		Name:      "adr-replay-pipe",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `printf v1 > "${OUT}/out.txt"`}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	pl1 := pipelineRec{Pipeline: p, State: stateRunning, Version: 1, SpecCommit: "spec-v1"}
	if err := d.savePipeline(&pl1); err != nil {
		t.Fatal(err)
	}
	if err := d.archiveVersion(&pl1); err != nil {
		t.Fatal(err)
	}

	orig := newJobRec(pl1, []client.Commit{{ID: c1.ID, Repo: "in", Branch: "master"}}, "adr-orig")
	orig.State = stateSuccess
	orig.Started = now()
	orig.ExecutionStarted = now()
	orig.Finished = now()
	orig.OutputCommit = "adr-out-v1"
	digest := adrReplayDigest
	orig.ImageDigest = &digest
	if err := d.saveJob(orig); err != nil {
		t.Fatal(err)
	}
	loadedOrig, err := d.loadJobRec(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedOrig.Manifest == nil {
		t.Fatal("original terminal job has no manifest")
	}
	origManifestJSON, err := json.Marshal(loadedOrig.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	origManifestID := loadedOrig.Manifest.ID

	// Move both the branch and the current pipeline definition; replay must
	// use neither.
	c2 := adrCommit(t, st, "in", "master", map[string]string{"a.txt": "v2"})
	p2 := p
	p2.Update = true
	p2.Transform = &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `printf v2 > "${OUT}/out.txt"`}}
	pl2 := pipelineRec{Pipeline: p2, State: stateRunning, Version: 2, SpecCommit: "spec-v2"}
	if err := d.savePipeline(&pl2); err != nil {
		t.Fatal(err)
	}
	if err := d.archiveVersion(&pl2); err != nil {
		t.Fatal(err)
	}

	// Recorded bindings still materialize the original commit, not c2.
	heads, err := d.requestHeads(loadedOrig)
	if err != nil {
		t.Fatalf("replay requestHeads: %v", err)
	}
	if len(heads) != 1 || heads[0].ID != c1.ID {
		t.Fatalf("replay inputs = %+v, want recorded %s not current %s", heads, c1.ID, c2.ID)
	}

	// Recorded archived pipeline version 1 is authoritative.
	versionRec, err := d.replayPipelineVersion(loadedOrig)
	if err != nil {
		t.Fatalf("replayPipelineVersion: %v", err)
	}
	if versionRec.Version != 1 || datumplan.TransformHash(versionRec.Pipeline.Transform) != datumplan.TransformHash(pl1.Pipeline.Transform) {
		t.Fatalf("replay pipeline version = v%d transform %+v, want archived v1", versionRec.Version, versionRec.Pipeline.Transform)
	}
	// Image digest is pinned, never a tag/latest fallback.
	pinned := pinnedImageReference(loadedOrig.Image, digest)
	if pinned != "alpine@"+digest || strings.Contains(pinned, ":3.21") {
		t.Fatalf("pinned image = %q, want alpine@%s without the tag", pinned, digest)
	}
	branch := replayBranchFor(loadedOrig.ID)
	if branch != "replay-"+loadedOrig.ID || branch == outputBranch(pl1) {
		t.Fatalf("replay branch = %q, want deterministic linked branch distinct from output %q", branch, outputBranch(pl1))
	}

	// Build the replay job record the way replay does: copied frozen
	// bindings, pinned digest/transform, linked branch, and prior attempts.
	prior := d.priorReplayAttempts(loadedOrig, client.ReplayModeFull, nil)
	tr := &client.Transform{Image: pinned, Cmd: append([]string(nil), loadedOrig.Transform.Cmd...)}
	rrec := &jobRec{
		ID:                  "adr-replay-job",
		Pipeline:            loadedOrig.Pipeline,
		State:               stateSuccess,
		Started:             now(),
		ExecutionStarted:    now(),
		Finished:            now(),
		Version:             loadedOrig.Version,
		SpecCommit:          loadedOrig.SpecCommit,
		Transform:           tr,
		Input:               loadedOrig.Input,
		InputBindings:       append([]inputBinding(nil), loadedOrig.InputBindings...),
		InputBindingVersion: loadedOrig.InputBindingVersion,
		InputCommits:        append([]string(nil), loadedOrig.InputCommits...),
		OutputCommit:        "adr-out-replay",
		Image:               pinned,
		ImageDigest:         &digest,
		Manual:              true,
		ReplayOf:            loadedOrig.ID,
		ReplayMode:          client.ReplayModeFull,
		ReplayBranch:        branch,
		Attempts:            prior,
	}
	if err := d.saveJob(rrec); err != nil {
		t.Fatal(err)
	}

	// The original manifest is untouched byte-for-byte.
	origAfter, err := d.loadJobRec(loadedOrig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if origAfter.Manifest == nil || origAfter.Manifest.ID != origManifestID {
		t.Fatalf("original manifest identity changed: %+v", origAfter.Manifest)
	}
	afterJSON, err := json.Marshal(origAfter.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterJSON) != string(origManifestJSON) {
		t.Fatalf("original manifest mutated:\nbefore %s\nafter  %s", origManifestJSON, afterJSON)
	}

	// The replay job's manifest carries the frozen binding, recorded
	// version/digest, and additive lineage/attempts.
	rep, err := d.loadJobRec(rrec.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := rep.Manifest
	if m == nil {
		t.Fatal("replay terminal job has no manifest")
	}
	if m.InputBindingVersion != inputBindingsVersion || len(m.Inputs) != 1 {
		t.Fatalf("replay manifest bindings = v%d %+v", m.InputBindingVersion, m.Inputs)
	}
	in := m.Inputs[0]
	if in.Repo != "in" || in.Branch != "master" || in.Commit != c1.ID {
		t.Fatalf("replay manifest input = %+v, want watched in/master@%s", in, c1.ID)
	}
	if m.PipelineVersion != 1 || m.ImageDigest == nil || *m.ImageDigest != digest {
		t.Fatalf("replay manifest version/digest = %d %v, want 1 %s", m.PipelineVersion, m.ImageDigest, digest)
	}
	if m.Transform.Image != pinned {
		t.Fatalf("replay manifest transform image = %q, want pinned %q", m.Transform.Image, pinned)
	}
	if m.ReplayOf != loadedOrig.ID || m.ReplayMode != client.ReplayModeFull || m.ReplayBranch != branch {
		t.Fatalf("replay manifest lineage = %+v", m)
	}
	if len(m.Attempts) != 2 || m.Attempts[0].JobID != loadedOrig.ID || m.Attempts[1].JobID != rrec.ID {
		t.Fatalf("replay manifest attempts = %+v, want original then replay", m.Attempts)
	}

	// Removing the archived recorded version while the current pipeline has
	// advanced must fail replay explicitly, never fall back to current.
	if err := os.Remove(d.versionPath(loadedOrig.Pipeline, loadedOrig.Version)); err != nil {
		t.Fatalf("remove archived version: %v", err)
	}
	if _, err := d.replayPipelineVersion(loadedOrig); err == nil || !strings.Contains(err.Error(), "not archived") {
		t.Fatalf("missing archived version err = %v, want explicit no-fallback error", err)
	}
}
