package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

const reproDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// reproRunner is a processRunner that advertises an immutable image
// digest (and an optional image availability error) for replay tests.
type reproRunner struct {
	*processRunner
	digest   string
	imageErr error
}

func (r *reproRunner) ImageDigest(string) (string, error) {
	if r.imageErr != nil {
		return "", r.imageErr
	}
	return r.digest, nil
}

func (r *reproRunner) ImageAvailable(string) error { return r.imageErr }

func rpNewDaemon(t *testing.T) (*daemon, *store.Store, *reproRunner) {
	t.Helper()
	d, st, _ := ibNewDaemon(t)
	rr := &reproRunner{processRunner: &processRunner{}, digest: reproDigest}
	d.runner = rr
	return d, st, rr
}

func rpSavePipeline(t *testing.T, d *daemon, p client.Pipeline, version int) pipelineRec {
	t.Helper()
	pl := pipelineRec{Pipeline: p, State: stateRunning, Version: version, SpecCommit: "spec-v" + string(rune('0'+version))}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	if err := d.archiveVersion(&pl); err != nil {
		t.Fatalf("archive pipeline version: %v", err)
	}
	return pl
}

func rpWaitTerminal(t *testing.T, d *daemon, id string) *jobRec {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if rec, err := d.loadJobRec(id); err == nil && terminalJobState(rec.State) && rec.Finished != "" {
			return rec
		}
		time.Sleep(5 * time.Millisecond)
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		t.Fatalf("job %s never terminal: %v", id, err)
	}
	t.Fatalf("job %s never terminal: %+v", id, rec)
	return nil
}

func rpTriggerAndWait(t *testing.T, d *daemon, pipeline string, cm client.Commit) *jobRec {
	t.Helper()
	d.triggerForCommit(cm)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range d.mustListJobs() {
			if j.Pipeline == pipeline {
				return rpWaitTerminal(t, d, j.ID)
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no job for pipeline %s", pipeline)
	return nil
}

func rpMux(t *testing.T, d *daemon) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	d.registerReplayRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func rpClient(srv *httptest.Server) *client.Client {
	return client.New(strings.TrimPrefix(srv.URL, "http://"))
}

// TestReproduceExportSchemaRedactionAndMissingFields covers the
// inspection/export contract: versioned export, redaction, explicit
// missing fields, and the read-only HTTP endpoint.
func TestReproduceExportSchemaRedactionAndMissingFields(t *testing.T) {
	d := maNewDaemon(t)
	rec := maSaveTerminalJob(t, d, &jobRec{
		ID:        "repro-secret-job",
		Pipeline:  "p",
		State:     stateFailure,
		Reason:    "boom",
		Transform: &client.Transform{Image: "alpine", Env: map[string]string{"API_TOKEN": "super-secret-env-value"}, Secrets: []client.SecretMount{{Name: "topsecret", Key: "token", EnvVar: "SECRET_ENV"}}},
	})
	_ = rec

	c := rpClient(rpMux(t, d))
	export, err := c.GetJobReproduce("repro-secret-job")
	if err != nil {
		t.Fatalf("GetJobReproduce: %v", err)
	}
	if export.SchemaVersion != client.ReproduceSchemaVersion {
		t.Fatalf("export schema version = %d, want 1", export.SchemaVersion)
	}
	if export.ExportedAt == "" {
		t.Fatal("export missing exportedAt")
	}
	if export.Manifest.JobID != "repro-secret-job" || export.Manifest.ID == "" {
		t.Fatalf("export manifest identity = %+v", export.Manifest)
	}
	// Incomplete job: missing fields are reported explicitly, never invented.
	gotMissing := map[string]bool{}
	for _, f := range export.MissingFields {
		gotMissing[f] = true
	}
	for _, f := range []string{"pipelineVersion", "inputs", "imageDigest", "outputCommit"} {
		if !gotMissing[f] {
			t.Errorf("missingFields missing %q (all=%v)", f, export.MissingFields)
		}
	}
	// The daemon stamped worker/timestamps evidence on save; those fields
	// are present rather than reported missing.
	for _, f := range []string{"worker.identity", "timestamps.finished", "transform.hash", "attempts"} {
		if gotMissing[f] {
			t.Errorf("present field %q reported missing (all=%v)", f, export.MissingFields)
		}
	}
	blob, _ := json.Marshal(export)
	if strings.Contains(string(blob), "super-secret-env-value") {
		t.Fatal("reproduce export leaked an environment value")
	}
	if !strings.Contains(string(blob), "API_TOKEN") || !strings.Contains(string(blob), "topsecret") {
		t.Fatalf("reproduce export lost redacted names: %s", blob)
	}
	if strings.Contains(string(blob), "token\":\"hidden") {
		t.Fatal("reproduce export leaked secret material")
	}

	// Reproduce is read-only: exporting again leaves the stored manifest
	// byte-for-byte identical in identity.
	again, err := d.resolveJobRec("repro-secret-job")
	if err != nil {
		t.Fatal(err)
	}
	if again.Manifest == nil || again.Manifest.ID != export.Manifest.ID {
		t.Fatalf("reproduce mutated the manifest: %+v", again.Manifest)
	}
}

// TestReproduceCompleteJobHasNoMissingFields verifies a fully recorded job
// exports with an empty missingFields list and includes every required
// section.
func TestReproduceCompleteJobHasNoMissingFields(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name:      "repro-complete",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `cp "${in}/"* "${OUT}/"`}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	rec := rpTriggerAndWait(t, d, p.Name, cm)
	if rec.State != stateSuccess {
		t.Fatalf("original job = %s (%s)", rec.State, rec.Reason)
	}
	export, err := d.reproduceExport(rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(export.MissingFields) != 0 {
		t.Fatalf("complete job reported missing fields: %v", export.MissingFields)
	}
	if len(export.Manifest.Inputs) != 1 || export.Manifest.Inputs[0].Commit != cm.ID {
		t.Fatalf("export inputs = %+v", export.Manifest.Inputs)
	}
	if export.Manifest.ImageDigest == nil || *export.Manifest.ImageDigest != reproDigest {
		t.Fatalf("export image digest = %v", export.Manifest.ImageDigest)
	}
	if export.Manifest.Worker.Identity == "" || len(export.Manifest.Attempts) != 1 || export.Manifest.OutputCommit == "" {
		t.Fatalf("export missing required evidence: %+v", export.Manifest)
	}
}

// TestReplayFullUsesRecordedVersionDigestAndLinkedBranch covers the full
// replay contract: archived pipeline version (not current head), recorded
// image digest pinned, new job linked with lineage, linked output branch
// that never overwrites the original output, and idempotent dedup.
func TestReplayFullUsesRecordedVersionDigestAndLinkedBranch(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "v1"})
	p := client.Pipeline{
		Name:      "replay-full",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `printf v1 > "${OUT}/out.txt"`}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateSuccess {
		t.Fatalf("original job = %s (%s)", orig.State, orig.Reason)
	}
	origManifestID := orig.Manifest.ID
	origBranch := "master"
	origHead := st.HeadCommit(p.Name, origBranch)
	if origHead != orig.OutputCommit {
		t.Fatalf("original head = %s, want %s", origHead, orig.OutputCommit)
	}

	// Advance the current pipeline to version 2 with a different transform.
	// Replay must use the archived recorded version 1, never the current head.
	p2 := p
	p2.Update = true
	p2.Transform = &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `printf v2 > "${OUT}/out.txt"`}}
	pl2 := pipelineRec{Pipeline: p2, State: stateRunning, Version: 2}
	if err := d.savePipeline(&pl2); err != nil {
		t.Fatal(err)
	}

	res, err := d.replayJob(orig.ID, false)
	if err != nil {
		t.Fatalf("replayJob: %v", err)
	}
	if res.ReplayOf != orig.ID || res.Mode != client.ReplayModeFull || res.JobID == "" || res.JobID == orig.ID {
		t.Fatalf("replay result = %+v", res)
	}
	if res.OutputBranch != replayBranchFor(orig.ID) {
		t.Fatalf("replay branch = %q, want %q", res.OutputBranch, replayBranchFor(orig.ID))
	}
	replayed := rpWaitTerminal(t, d, res.JobID)
	if replayed.State != stateSuccess {
		t.Fatalf("replay job = %s (%s)", replayed.State, replayed.Reason)
	}
	if replayed.OutputCommit == "" || replayed.OutputCommit == orig.OutputCommit {
		t.Fatalf("replay output commit = %q, want new commit distinct from %q", replayed.OutputCommit, orig.OutputCommit)
	}
	// Recorded version 1 executed (v1 content), not current version 2.
	got, err := st.GetFile(replayed.OutputCommit, "out.txt")
	if err != nil || string(got) != "v1" {
		t.Fatalf("replay output = %q, %v; want v1 from recorded pipeline version", got, err)
	}
	// Old outputs are never overwritten: original commit content and the
	// pipeline's normal output branch head are unchanged.
	origGot, err := st.GetFile(orig.OutputCommit, "out.txt")
	if err != nil || string(origGot) != "v1" {
		t.Fatalf("original output changed: %q, %v", origGot, err)
	}
	afterHead := st.HeadCommit(p.Name, origBranch)
	if afterHead != orig.OutputCommit {
		t.Fatalf("normal output branch head moved: %s, want %s", afterHead, orig.OutputCommit)
	}
	replayHead := st.HeadCommit(p.Name, replayBranchFor(orig.ID))
	if replayHead != replayed.OutputCommit {
		t.Fatalf("replay branch head = %s, want %s", replayHead, replayed.OutputCommit)
	}
	// Lineage: new job linked, original manifest untouched, new manifest
	// carries replay fields and linked attempts.
	if replayed.ReplayOf != orig.ID || replayed.ReplayMode != client.ReplayModeFull || replayed.ReplayBranch != replayBranchFor(orig.ID) {
		t.Fatalf("replay job lineage = %+v", replayed)
	}
	if replayed.Manifest == nil {
		t.Fatal("replay job has no manifest")
	}
	if replayed.Manifest.ReplayOf != orig.ID || replayed.Manifest.ReplayBranch != replayBranchFor(orig.ID) {
		t.Fatalf("replay manifest lineage = %+v", replayed.Manifest)
	}
	if replayed.Manifest.ImageDigest == nil || *replayed.Manifest.ImageDigest != reproDigest {
		t.Fatalf("replay digest = %v", replayed.Manifest.ImageDigest)
	}
	wantPinned := "alpine@" + reproDigest
	if replayed.Manifest.Transform.Image != wantPinned {
		t.Fatalf("replay transform image = %q, want pinned %q", replayed.Manifest.Transform.Image, wantPinned)
	}
	if len(replayed.Manifest.Attempts) != 2 {
		t.Fatalf("replay attempts = %+v, want original + replay", replayed.Manifest.Attempts)
	}
	if replayed.Manifest.Attempts[0].JobID != orig.ID || replayed.Manifest.Attempts[1].JobID != replayed.ID {
		t.Fatalf("replay attempt lineage = %+v", replayed.Manifest.Attempts)
	}
	origAfter, err := d.loadJobRec(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if origAfter.Manifest == nil || origAfter.Manifest.ID != origManifestID {
		t.Fatalf("original manifest changed: %+v", origAfter.Manifest)
	}

	// Idempotency: a repeated replay returns the existing successful job.
	res2, err := d.replayJob(orig.ID, false)
	if err != nil {
		t.Fatalf("second replay: %v", err)
	}
	if !res2.Deduplicated || res2.JobID != replayed.ID {
		t.Fatalf("second replay = %+v, want deduplicated %s", res2, replayed.ID)
	}
}

// TestReplayRefusesCurrentHeadFallbackWhenVersionMissing pins that replay
// never silently falls back to the current pipeline version when the
// recorded version archive is absent and the pipeline has advanced.
func TestReplayRefusesCurrentHeadFallbackWhenVersionMissing(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "v1"})
	p := client.Pipeline{
		Name:      "replay-missing-ver",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `cp "${in}/"* "${OUT}/"`}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateSuccess {
		t.Fatalf("original job = %s (%s)", orig.State, orig.Reason)
	}
	// Remove the archived version and advance the current pipeline to v2.
	if err := os.Remove(d.versionPath(p.Name, 1)); err != nil {
		t.Fatal(err)
	}
	pl2 := pipelineRec{Pipeline: p, State: stateRunning, Version: 2}
	if err := d.savePipeline(&pl2); err != nil {
		t.Fatal(err)
	}
	if _, err := d.replayJob(orig.ID, false); err == nil {
		t.Fatal("replay must fail when recorded version is unarchived and current version differs")
	} else if !strings.Contains(err.Error(), "will not fall back") {
		t.Fatalf("error = %v, want explicit no-fallback message", err)
	}
}

// TestReplayMissingImageAndDigestErrors pins clear errors for a missing
// recorded digest and an unavailable recorded image.
func TestReplayMissingImageAndDigestErrors(t *testing.T) {
	d, st, rr := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name:      "replay-image",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `cp "${in}/"* "${OUT}/"`}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateSuccess {
		t.Fatalf("original job = %s (%s)", orig.State, orig.Reason)
	}
	// Missing image: the runner reports the pinned image is unavailable.
	rr.imageErr = errors.New("No such image: alpine@sha256:deadbeef")
	before := len(d.mustListJobs())
	if _, err := d.replayJob(orig.ID, false); err == nil {
		t.Fatal("replay with missing image should fail")
	} else if !strings.Contains(err.Error(), "not available") || !strings.Contains(err.Error(), "recorded image") {
		t.Fatalf("missing image error = %v", err)
	}
	if got := len(d.mustListJobs()); got != before {
		t.Fatalf("missing image created a job: %d -> %d", before, got)
	}
	rr.imageErr = nil

	// Missing recorded digest: reject explicitly, never use latest digest.
	noDigest := maSaveTerminalJob(t, d, &jobRec{
		ID: "replay-no-digest", Pipeline: p.Name, State: stateFailure,
		Version: 1, Transform: p.Transform, Input: p.Input, Image: p.Transform.Image,
	})
	if noDigest.ImageDigest != nil {
		t.Fatal("fixture should have nil digest")
	}
	if _, err := d.replayJob("replay-no-digest", false); err == nil {
		t.Fatal("replay with no recorded digest should fail")
	} else if !strings.Contains(err.Error(), "no recorded image digest") {
		t.Fatalf("missing digest error = %v", err)
	}
}

// TestReplayUnavailableWorkerError pins the preflight error when the
// original execution used a remote worker that is no longer registered.
func TestReplayUnavailableWorkerError(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name:      "replay-worker",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `cp "${in}/"* "${OUT}/"`}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	pl := rpSavePipeline(t, d, p, 1)
	if _, err := st.LoadCommitByID(cm.ID); err != nil {
		t.Fatal(err)
	}
	rec := newJobRec(pl, []client.Commit{{ID: cm.ID, Repo: "in", Branch: "master"}}, "replay-worker-orig")
	rec.State = stateFailure
	rec.Reason = "boom"
	rec.Finished = now()
	rec.Worker = "gone-worker"
	rec.WorkerKind = "worker"
	digest := reproDigest
	rec.ImageDigest = &digest
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := d.replayJob(rec.ID, false); err == nil {
		t.Fatal("replay with unavailable worker should fail")
	} else if !strings.Contains(err.Error(), "unavailable") || !strings.Contains(err.Error(), "gone-worker") {
		t.Fatalf("unavailable worker error = %v", err)
	}
}

// TestReplayFailedOnlySkipsSuccessesReportsCountsAndLinksAttempts covers
// --failed-only: only failed datums re-execute, successful items are not
// re-executed, counts are reported, original manifest is preserved, and
// repeat calls deduplicate.
func TestReplayFailedOnlySkipsSuccessesReportsCountsAndLinksAttempts(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A", "b.txt": "B"})
	script := `echo x >> "$HOME/exec.log"; if [ -f "$HOME/replay-ok" ] || [ ! -f "${in}/b.txt" ]; then cp "${in}/"* "${OUT}/" || true; exit 0; fi; exit 1`
	p := client.Pipeline{
		Name:      "replay-failed-only",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", script}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateFailure {
		t.Fatalf("original job = %s (%s), want failure", orig.State, orig.Reason)
	}
	if orig.Failed == 0 || orig.Processed == 0 {
		t.Fatalf("expected mixed outcomes, got processed=%d failed=%d", orig.Processed, orig.Failed)
	}
	origManifestID := orig.Manifest.ID
	var origFailedIDs []string
	for id, state := range orig.DatumStates {
		if state == stateFailed {
			origFailedIDs = append(origFailedIDs, id)
		}
	}
	if len(origFailedIDs) != 1 {
		t.Fatalf("failed datum ids = %v, want 1", origFailedIDs)
	}
	execLog := filepath.Join(home, "exec.log")
	readLines := func() int {
		b, err := os.ReadFile(execLog)
		if err != nil {
			t.Fatalf("read exec log: %v", err)
		}
		return len(strings.Split(strings.TrimSpace(string(b)), "\n"))
	}
	if got := readLines(); got != 2 {
		t.Fatalf("original executions = %d, want 2", got)
	}
	// Allow the datum transform to succeed on replay.
	if err := os.WriteFile(filepath.Join(home, "replay-ok"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := d.replayJob(orig.ID, true)
	if err != nil {
		t.Fatalf("failed-only replay: %v", err)
	}
	if res.Replayed != 1 || res.Skipped != 1 || res.Unreplayable != 0 {
		t.Fatalf("failed-only counts = %+v, want replayed=1 skipped=1 unreplayable=0", res)
	}
	replayed := rpWaitTerminal(t, d, res.JobID)
	if replayed.State != stateSuccess {
		t.Fatalf("failed-only replay job = %s (%s)", replayed.State, replayed.Reason)
	}
	if replayed.Processed != 1 || replayed.Skipped != 1 {
		t.Fatalf("failed-only replay processed=%d skipped=%d, want 1/1", replayed.Processed, replayed.Skipped)
	}
	// Only the failed datum ran: 2 original + 1 replay = 3.
	if got := readLines(); got != 3 {
		t.Fatalf("total executions = %d, want 3 (successful item must not re-execute)", got)
	}
	// Replay output carries both the replayed failed datum and the carried
	// successful datum on the linked branch.
	for _, f := range []string{"a.txt", "b.txt"} {
		if b, err := st.GetFile(replayed.OutputCommit, f); err != nil || string(b) != strings.ToUpper(strings.TrimSuffix(f, ".txt")) {
			t.Fatalf("replay output %s = %q, %v", f, b, err)
		}
	}
	if replayed.ReplayOf != orig.ID || replayed.ReplayMode != client.ReplayModeFailedOnly {
		t.Fatalf("replay lineage = %+v", replayed)
	}
	if !sameStrings(replayed.ReplayOnlyDatums, origFailedIDs) {
		t.Fatalf("replay only datums = %v, want %v", replayed.ReplayOnlyDatums, origFailedIDs)
	}
	if replayed.Manifest == nil || len(replayed.Manifest.Attempts) != 2 {
		t.Fatalf("replay manifest attempts = %+v", replayed.Manifest)
	}
	origAfter, err := d.loadJobRec(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if origAfter.Manifest.ID != origManifestID || origAfter.OutputCommit != orig.OutputCommit {
		t.Fatalf("original manifest/output mutated: %+v", origAfter)
	}

	// Idempotent: repeating failed-only returns the existing successful
	// replay and does not execute the datum again.
	res2, err := d.replayJob(orig.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Deduplicated || res2.JobID != replayed.ID {
		t.Fatalf("repeat failed-only = %+v, want deduplicated %s", res2, replayed.ID)
	}
	if got := readLines(); got != 3 {
		t.Fatalf("repeat replay re-executed work: executions=%d, want 3", got)
	}

	// Failed-only on a successful job reports all datums skipped and
	// creates no job. The replay-ok marker is in place, so the same
	// recorded transform now succeeds for every datum.
	cm2 := ibCommit(t, st, "in", "master", map[string]string{"c.txt": "C"})
	okJob := rpTriggerAndWait(t, d, p.Name, cm2)
	if okJob.State != stateSuccess {
		t.Fatalf("second job = %s (%s)", okJob.State, okJob.Reason)
	}
	skipRes, err := d.replayJob(okJob.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if skipRes.JobID != "" || skipRes.Replayed != 0 || skipRes.Skipped != 3 || skipRes.Unreplayable != 0 {
		t.Fatalf("failed-only on success = %+v", skipRes)
	}
}

// TestReplayRetryAndRestartLineage covers failed-replay retry (new attempt
// linked) and daemon restart recovery preserving replay lineage.
func TestReplayRetryAndRestartLineage(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name:      "replay-retry",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "exit 1"}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateFailure {
		t.Fatalf("original job = %s, want failure", orig.State)
	}
	res1, err := d.replayJob(orig.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	r1 := rpWaitTerminal(t, d, res1.JobID)
	if r1.State != stateFailure {
		t.Fatalf("first replay = %s, want failure", r1.State)
	}
	// Retry after failure creates a new attempt linked to the original.
	res2, err := d.replayJob(orig.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Deduplicated || res2.JobID == res1.JobID {
		t.Fatalf("retry after failure should create a new job: %+v", res2)
	}
	r2 := rpWaitTerminal(t, d, res2.JobID)
	if r2.State != stateFailure {
		t.Fatalf("second replay = %s, want failure", r2.State)
	}
	if r2.ReplayOf != orig.ID || len(r2.Manifest.Attempts) != 3 {
		t.Fatalf("second replay lineage = %+v", r2.Manifest)
	}
	if r2.Manifest.Attempts[0].JobID != orig.ID || r2.Manifest.Attempts[1].JobID != r1.ID || r2.Manifest.Attempts[2].JobID != r2.ID {
		t.Fatalf("attempt chain = %+v", r2.Manifest.Attempts)
	}

	// Restart recovery: a queued replay job is settled failed with its
	// lineage preserved, and a fresh replay creates another linked attempt.
	// The queued replay record is written durably without starting a
	// goroutine, simulating a daemon that died before the job ran.
	queued := &jobRec{
		ID: "replay-queued-restart", Pipeline: p.Name, State: stateQueued,
		Started: now(), Version: 1, Transform: orig.Transform, Input: orig.Input,
		InputBindings: orig.InputBindings, InputBindingVersion: orig.InputBindingVersion,
		InputCommits: orig.InputCommits, Image: orig.Image, ImageDigest: orig.ImageDigest,
		ReplayOf: orig.ID, ReplayMode: client.ReplayModeFull,
		ReplayBranch: replayBranchFor(orig.ID),
	}
	if err := d.saveJob(queued); err != nil {
		t.Fatal(err)
	}
	// Simulate a restart: a fresh daemon marks the queued replay failed.
	d2 := &daemon{state: d.state, name: d.name, store: store.New(filepath.Join(d.state, "store")), runner: &reproRunner{processRunner: &processRunner{}, digest: reproDigest}, running: map[string]*runningJob{}}
	t.Cleanup(func() { waitTerminalDeliveries(t, d2) })
	d2.markStaleJobsFailed()
	qRec, err := d2.loadJobRec(queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if qRec.State != stateFailure || qRec.Reason != reasonDaemonRestarted {
		t.Fatalf("queued replay after restart = %s (%s)", qRec.State, qRec.Reason)
	}
	if qRec.ReplayOf != orig.ID || qRec.ReplayMode != client.ReplayModeFull {
		t.Fatalf("restart lost replay lineage: %+v", qRec)
	}
	// The original manifest is still intact after restart.
	orig2, err := d2.loadJobRec(orig.ID)
	if err != nil || orig2.Manifest == nil || orig2.Manifest.ID != orig.Manifest.ID {
		t.Fatalf("restart mutated original manifest: %+v, %v", orig2, err)
	}
	// Retrying from the restarted daemon creates a new linked attempt.
	res3, err := d2.replayJob(orig.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res3.Deduplicated || res3.JobID == queued.ID {
		t.Fatalf("post-restart retry = %+v, want new job", res3)
	}
	_ = rpWaitTerminal(t, d2, res3.JobID)
}

// TestReplayFailedOnlyUnreplayableCounts pins explicit unreplayable
// reporting for missing datum outcomes and broken input bindings.
func TestReplayFailedOnlyUnreplayableCounts(t *testing.T) {
	d, _, _ := rpNewDaemon(t)
	digest := reproDigest
	p := client.Pipeline{
		Name:      "failed-only-unreplayable",
		Transform: &client.Transform{Image: "alpine"},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	badBinding := []inputBinding{{Key: "in", Name: "in", Repo: "in", Branch: "master", Commit: "missing-commit-id"}}
	rec := maSaveTerminalJob(t, d, &jobRec{
		ID: "failed-only-unreplayable", Pipeline: p.Name, State: stateFailure, Reason: "boom",
		Version: 1, Transform: p.Transform, Input: p.Input, Image: "alpine", ImageDigest: &digest,
		InputBindingVersion: 1, InputBindings: badBinding,
		DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{
			"d1": stateFailed,
			"d2": stateSuccess,
		},
	})
	// No input bindings/commits exist for this synthetic record, so the
	// failed datum cannot be reconstructed: report unreplayable and no job.
	res, err := d.replayJob(rec.ID, true)
	if err != nil {
		t.Fatalf("failed-only should report, not fail: %v", err)
	}
	if res.JobID != "" || res.Skipped != 1 || res.Unreplayable != 1 || res.Replayed != 0 {
		t.Fatalf("unreplayable summary = %+v", res)
	}
	if len(res.UnreplayableReasons) == 0 {
		t.Fatal("unreplayable items need explicit reasons")
	}

	// Job-level failure with no failed datums is explicitly unreplayable.
	rec2 := maSaveTerminalJob(t, d, &jobRec{
		ID: "failed-only-job-level", Pipeline: p.Name, State: stateFailure, Reason: "egress failed",
		Version: 1, Transform: p.Transform, Input: p.Input, Image: "alpine", ImageDigest: &digest,
		InputBindingVersion: 1, InputBindings: badBinding,
		DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateSuccess},
	})
	res2, err := d.replayJob(rec2.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if res2.JobID != "" || res2.Skipped != 1 || res2.Unreplayable != 1 {
		t.Fatalf("job-level unreplayable summary = %+v", res2)
	}
}

// TestReplayAPIEndpoints exercises the HTTP registration helper directly.
func TestReplayAPIEndpoints(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A"})
	p := client.Pipeline{
		Name:      "replay-api",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `cp "${in}/"* "${OUT}/"`}},
		Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	c := rpClient(rpMux(t, d))
	export, err := c.GetJobReproduce(orig.ID)
	if err != nil || export.SchemaVersion != 1 || export.Manifest.JobID != orig.ID {
		t.Fatalf("GetJobReproduce = %+v, %v", export, err)
	}
	if _, err := c.GetJobReproduce("no-such-job"); err == nil {
		t.Fatal("reproduce of unknown job should fail")
	}
	res, err := c.ReplayJob(orig.ID, false)
	if err != nil || res.JobID == "" || res.ReplayOf != orig.ID {
		t.Fatalf("ReplayJob = %+v, %v", res, err)
	}
	// Wait via the job wait endpoint registered on the daemon's real mux is
	// not part of registerReplayRoutes; wait on the durable record.
	rpWaitTerminal(t, d, res.JobID)
	if _, err := c.ReplayJob("no-such-job", false); err == nil {
		t.Fatal("replay of unknown job should fail")
	}
}
