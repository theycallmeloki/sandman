package main

// Observable job evidence: the record distinguishes queue-entry time
// (`started`) from the real execution start (`executionStarted`), and
// carries the immutable image digest beside the declared reference. These
// tests pin the run-observability/v1 projection's inputs: queue wait vs
// execution duration, digest propagation through the control-plane and
// worker paths, and explicit unknown/default behaviour for old records.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func readJobRec(t *testing.T, dir, id string) jobRec {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "jobs", id, "job.json"))
	if err != nil {
		t.Fatalf("read job %s: %v", id, err)
	}
	var rec jobRec
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("decode job %s: %v", id, err)
	}
	return rec
}

func waitForJobState(t *testing.T, dir, id, state string) jobRec {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rec, err := func() (jobRec, error) {
			b, err := os.ReadFile(filepath.Join(dir, "jobs", id, "job.json"))
			if err != nil {
				return jobRec{}, err
			}
			var rec jobRec
			return rec, json.Unmarshal(b, &rec)
		}(); err == nil && rec.State == state {
			return rec
		}
		time.Sleep(2 * time.Millisecond)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "jobs", id, "job.json"))
	t.Fatalf("job %s never reached state %q: %s", id, state, b)
	return jobRec{}
}

// TestJobExecutionStartIsNotQueueEntry pins the timing evidence: while the
// per-pipeline gate still holds the job, the record has a queue-entry
// Started but no ExecutionStarted. Once the slot is handed over,
// ExecutionStarted appears between Started and Finished, so a projection
// can compute queue wait and execution duration separately.
func TestJobExecutionStartIsNotQueueEntry(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{state: dir, name: "test", runner: processRunner{}, running: map[string]*runningJob{}}
	d.store = store.New(filepath.Join(dir, "store"))
	pl := pipelineRec{Pipeline: client.Pipeline{
		Name:      "timing-pipeline",
		Transform: &client.Transform{Image: "alpine:3.21"},
		Input:     &client.Input{Repo: "in", Branch: "master"},
	}}

	// Hold the pipeline's only slot so the new job is genuinely queued.
	gate := d.jobGate("timing-pipeline")
	holder := &runningJob{cancelCh: make(chan struct{})}
	if !gate.enter(holder) {
		t.Fatal("the first gate entrant was refused the free slot")
	}

	id := "timing-job"
	rj := d.registerRunning(id, "timing-pipeline")
	rec := newJobRec(pl, nil, id)
	if rec.Started == "" {
		t.Fatal("a queued job has no queue-entry Started")
	}
	if rec.ExecutionStarted != "" {
		t.Fatalf("a job created in the queued state already has ExecutionStarted=%q", rec.ExecutionStarted)
	}
	go d.runJob(pl, nil, id, "", rec, rj)

	queued := waitForJobState(t, dir, id, stateQueued)
	if queued.ExecutionStarted != "" {
		t.Fatalf("queued job has ExecutionStarted=%q, want absent", queued.ExecutionStarted)
	}
	if queued.Started != rec.Started {
		t.Fatalf("queue-entry Started changed while queued: %q -> %q", rec.Started, queued.Started)
	}

	// Hand the slot to the queued job; it has no input heads, so it settles
	// successfully with nothing to produce.
	gate.release()
	select {
	case <-rj.done:
	case <-time.After(5 * time.Second):
		t.Fatal("job did not settle after the gate handed it the slot")
	}

	settled := readJobRec(t, dir, id)
	if settled.State != stateSuccess {
		t.Fatalf("settled state = %q, want success", settled.State)
	}
	if settled.ExecutionStarted == "" {
		t.Fatal("executed job has no ExecutionStarted — queue wait and execution duration cannot be separated")
	}
	started, err := time.Parse(time.RFC3339Nano, settled.Started)
	if err != nil {
		t.Fatalf("parse Started: %v", err)
	}
	execStarted, err := time.Parse(time.RFC3339Nano, settled.ExecutionStarted)
	if err != nil {
		t.Fatalf("parse ExecutionStarted: %v", err)
	}
	finished, err := time.Parse(time.RFC3339Nano, settled.Finished)
	if err != nil {
		t.Fatalf("parse Finished: %v", err)
	}
	if execStarted.Before(started) {
		t.Fatalf("ExecutionStarted %s precedes queue-entry Started %s", settled.ExecutionStarted, settled.Started)
	}
	if finished.Before(execStarted) {
		t.Fatalf("Finished %s precedes ExecutionStarted %s", settled.Finished, settled.ExecutionStarted)
	}

	// The API projection exposes the same timestamps and no fabricated
	// evidence for an image that never ran.
	job := settled.job()
	if job.ExecutionStarted != settled.ExecutionStarted || job.Started != settled.Started {
		t.Fatalf("client.Job timing = started %q executionStarted %q, want %q/%q",
			job.Started, job.ExecutionStarted, settled.Started, settled.ExecutionStarted)
	}
}

// TestBackgroundJobExecutionStart pins the long-lived paths: a spout (and,
// by the same transition, a service) records a real execution start when
// the gate hands it the slot, while its digest stays explicitly unknown
// when the runtime exposes no repo digest.
func TestBackgroundJobExecutionStart(t *testing.T) {
	recFile := filepath.Join(t.TempDir(), "docker-args")
	fakeDocker(t, recFile)
	d := &daemon{state: t.TempDir(), runner: &blockingRunner{}, running: map[string]*runningJob{}}
	d.store = store.New(filepath.Join(d.state, "store"))
	pl := &pipelineRec{Pipeline: client.Pipeline{
		Name:      "spout-observability",
		Spout:     &client.Spout{},
		Transform: &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
	}}
	id := d.spawnSpoutJob(pl, false)
	defer d.cancelJob(id)

	deadline := time.Now().Add(5 * time.Second)
	for {
		var rec jobRec
		b, err := os.ReadFile(filepath.Join(d.state, "jobs", id, "job.json"))
		if err == nil {
			_ = json.Unmarshal(b, &rec)
		}
		if err == nil && rec.State == stateRunning {
			if rec.ExecutionStarted == "" {
				t.Fatal("running spout job has no ExecutionStarted")
			}
			if rec.ImageDigest != nil {
				t.Fatalf("spout digest fabricated without a repo digest: %q", *rec.ImageDigest)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("spout job never reached running: %+v", rec)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestStaleJobPreservesExecutionEvidence pins the restart repair path: a
// job that was executing when the daemon died settles failed, but keeps
// its real start and observed digest — the failure record must not erase
// what already ran.
func TestStaleJobPreservesExecutionEvidence(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{state: dir, running: map[string]*runningJob{}}
	d.store = store.New(filepath.Join(dir, "store"))
	digest := "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	rec := jobRec{
		ID: "stale-job", Pipeline: "p", State: stateRunning,
		Started: "2026-11-24T08:09:00Z", ExecutionStarted: "2026-11-24T08:10:00Z",
		Image: "registry.example/app:1", ImageDigest: &digest,
	}
	if err := d.saveJob(&rec); err != nil {
		t.Fatalf("save running job: %v", err)
	}
	d.markStaleJobsFailed()
	settled := readJobRec(t, dir, "stale-job")
	if settled.State != stateFailure || settled.Reason != reasonDaemonRestarted {
		t.Fatalf("stale job settled as %q/%q", settled.State, settled.Reason)
	}
	if settled.ExecutionStarted != rec.ExecutionStarted || settled.Image != rec.Image {
		t.Fatalf("stale job lost execution evidence: %+v", settled)
	}
	if settled.ImageDigest == nil || *settled.ImageDigest != digest {
		t.Fatalf("stale job digest = %v, want %q", settled.ImageDigest, digest)
	}
	if settled.Finished == "" {
		t.Fatal("stale job has no terminal Finished")
	}
}

// TestImageDigestPropagation pins both execution paths: the container
// backend resolves the immutable repo digest for the image it ran, the
// remote worker returns that digest in its result, and the job record
// exposes it beside the reference. A digest already pinned in the reference
// is used as-is without consulting docker.
func TestImageDigestPropagation(t *testing.T) {
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const repoDigest = "registry.example/pemqual/fabric@" + digest

	// A fake docker: `image inspect` reports the RepoDigests list, `run`
	// succeeds. Nothing touches a real daemon.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"),
		[]byte("#!/bin/sh\nif [ \"$1\" = \"image\" ]; then printf '%s' \"$REPO_DIGESTS\"; exit 0; fi\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("REPO_DIGESTS", `["`+repoDigest+`"]`)

	res := containerRunner{}.Run(JobSpec{Image: "registry.example/pemqual/fabric:af649a8", Name: "digest-test", OutDir: t.TempDir(), Cmd: []string{"true"}, ResolveImageDigest: true})
	if res.Code != 0 {
		t.Fatalf("fake docker run failed: code %d tail %q", res.Code, res.Tail)
	}
	if res.ImageDigest != digest {
		t.Fatalf("container run digest = %q, want %q", res.ImageDigest, digest)
	}

	// The worker's exec result carries the digest to the control plane.
	worker := runExec("node", execRequest{
		JobID: "j1", Cname: "sandman-j1-0-1", Image: "registry.example/pemqual/fabric:af649a8",
		Cmd: []string{"true"},
	})
	if worker.PrimaryCode != 0 {
		t.Fatalf("worker exec failed: %+v", worker)
	}
	if worker.ImageDigest != digest {
		t.Fatalf("worker exec digest = %q, want %q", worker.ImageDigest, digest)
	}

	// The worker's remote-service start returns the same digest so the
	// control plane can record a placed service's executed image.
	serviceDigest, err := runRemoteService(serviceStartRequest{
		Name: "digest-service", Image: "registry.example/pemqual/fabric:af649a8", InternalPort: 18080,
	})
	defer stopRemoteService("digest-service")
	if err != nil {
		t.Fatalf("remote service start: %v", err)
	}
	if serviceDigest != digest {
		t.Fatalf("remote service digest = %q, want %q", serviceDigest, digest)
	}

	// A digest pinned in the reference needs no runtime lookup at all.
	pinned, err := (containerRunner{}).ImageDigest(repoDigest)
	if err != nil || pinned != digest {
		t.Fatalf("pinned reference digest = %q (%v), want %q", pinned, err, digest)
	}

	// The control-plane record carries the reference and the digest.
	d := &daemon{state: t.TempDir(), runner: stubDigestRunner{digest: digest}}
	d.store = store.New(filepath.Join(d.state, "store"))
	pl := pipelineRec{Pipeline: client.Pipeline{
		Name:      "p",
		Transform: &client.Transform{Image: "registry.example/pemqual/fabric:af649a8"},
	}}
	rec := newJobRec(pl, nil, "record-job")
	if rec.Image != "registry.example/pemqual/fabric:af649a8" {
		t.Fatalf("job record image = %q, want the declared reference", rec.Image)
	}
	if rec.ImageDigest != nil {
		t.Fatalf("job record fabricates a digest before execution: %q", *rec.ImageDigest)
	}
	jx := &jobExec{d: d, id: rec.ID, pl: pl}
	// A job whose datums were all skipped never executed the image; a
	// cached local digest must not be presented as executed evidence.
	d.applyImageDigest(rec, jx)
	if rec.ImageDigest != nil {
		t.Fatalf("unexecuted image claimed a digest: %q", *rec.ImageDigest)
	}
	jx.noteImageExecution()
	d.applyImageDigest(rec, jx)
	if rec.ImageDigest == nil || *rec.ImageDigest != digest {
		t.Fatalf("job record digest = %v, want %q", rec.ImageDigest, digest)
	}
	job := rec.job()
	if job.ImageDigest == nil || *job.ImageDigest != digest || job.Image != rec.Image {
		t.Fatalf("client.Job digest propagation = image %q digest %v", job.Image, job.ImageDigest)
	}
}

// stubDigestRunner is a Runner with the optional ImageDigester capability:
// it lets a test observe the control-plane digest lookup without docker.
type stubDigestRunner struct{ digest string }

func (stubDigestRunner) Run(JobSpec) RunResult                { return RunResult{} }
func (stubDigestRunner) Kill(string) error                    { return nil }
func (r stubDigestRunner) ImageDigest(string) (string, error) { return r.digest, nil }

// TestImageDigestSelection pins the RepoDigests selection rule: the entry
// naming the same repository wins over an unrelated digest, malformed
// entries are dropped, and a tag-only image still resolves through docker.
func TestImageDigestSelection(t *testing.T) {
	const want = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const other = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	got := chooseRepoDigest("registry.example:5000/app:tag", []string{
		"registry.example/other@" + other,
		"not-a-digest",
		"registry.example:5000/app@" + want,
	})
	if got != want {
		t.Fatalf("repo-matched digest = %q, want %q", got, want)
	}
	if got := chooseRepoDigest("app", []string{"app@" + want}); got != want {
		t.Fatalf("single repo digest = %q, want %q", got, want)
	}
	if got := chooseRepoDigest("app", []string{"app@sha256:xyz"}); got != "" {
		t.Fatalf("malformed digest accepted: %q", got)
	}
	if imageRepository("registry.example:5000/app:tag") != "registry.example:5000/app" {
		t.Fatalf("imageRepository mangled a host:port reference: %q", imageRepository("registry.example:5000/app:tag"))
	}
	if !validImageDigest(want) || validImageDigest("sha256:short") {
		t.Fatal("digest validation does not enforce the contract shape")
	}
}

// TestJobRecordBackwardCompatibility pins old-record and unknown-evidence
// handling: a pre-observability record (no executionStarted/imageDigest)
// decodes cleanly, exposes explicit absence, and serializes the digest as
// JSON null rather than a zero string. Old readers are unaffected because
// the added fields are additive.
func TestJobRecordBackwardCompatibility(t *testing.T) {
	legacy := []byte(`{"id":"old","pipeline":"p","state":"success","started":"2026-11-24T08:09:00Z","finished":"2026-11-24T08:20:00Z"}`)
	var rec jobRec
	if err := json.Unmarshal(legacy, &rec); err != nil {
		t.Fatalf("decode legacy job record: %v", err)
	}
	if rec.ExecutionStarted != "" {
		t.Fatalf("legacy record gained ExecutionStarted=%q", rec.ExecutionStarted)
	}
	if rec.ImageDigest != nil {
		t.Fatalf("legacy record gained a digest: %q", *rec.ImageDigest)
	}
	if rec.Image != "" {
		t.Fatalf("legacy record gained an image reference: %q", rec.Image)
	}

	out, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal legacy record: %v", err)
	}
	if strings.Contains(string(out), "executionStarted") {
		t.Fatalf("unknown execution start serialized as a value: %s", out)
	}
	if !strings.Contains(string(out), `"imageDigest":null`) {
		t.Fatalf("unknown digest is not explicit JSON null: %s", out)
	}

	job := rec.job()
	if job.ExecutionStarted != "" || job.ImageDigest != nil {
		t.Fatalf("legacy client.Job fabricated evidence: %+v", job)
	}
	apiJSON, err := json.Marshal(job)
	if err != nil {
		t.Fatalf("marshal API job: %v", err)
	}
	if strings.Contains(string(apiJSON), "executionStarted") || !strings.Contains(string(apiJSON), `"imageDigest":null`) {
		t.Fatalf("API job payload does not expose explicit unknown evidence: %s", apiJSON)
	}

	// The reverse direction: a job record decoded from a new server by an
	// old client-shaped struct still carries the legacy fields.
	var minimal struct {
		Started  string `json:"started"`
		Finished string `json:"finished"`
	}
	if err := json.Unmarshal([]byte(`{"started":"a","finished":"b","executionStarted":"c","imageDigest":null}`), &minimal); err != nil {
		t.Fatalf("old reader rejected additive fields: %v", err)
	}
	if minimal.Started != "a" || minimal.Finished != "b" {
		t.Fatalf("legacy fields = %+v", minimal)
	}
}
