package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	datumplan "sandman/internal/datum"
)

type retentionEvidenceFixture struct {
	d           *daemon
	job         *jobRec
	raw         client.Commit
	out         client.Commit
	datumSHA    map[string]string
	finalSHA    string
	artifactDir string
	scratchOut  string
	logPath     string
}

func newRetentionEvidenceFixture(t *testing.T) *retentionEvidenceFixture {
	t.Helper()
	d := newHealthTestDaemon(t)
	d.name = "evidence-daemon"
	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	oldStr := old.Format(time.RFC3339Nano)

	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "hello"}, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "combined"}, nil, []string{raw.ID})

	partA := datasetTestSHA("part-a")
	partB := datasetTestSHA("part-b")
	if _, err := d.store.WriteBlob([]byte("part-a")); err != nil {
		t.Fatalf("write datum-a blob: %v", err)
	}
	if _, err := d.store.WriteBlob([]byte("part-b")); err != nil {
		t.Fatalf("write datum-b blob: %v", err)
	}
	finalSHA := datasetTestSHA("combined")
	inputSHA := datasetTestSHA("hello")

	scratchOut := filepath.Join(d.jobDir("job-1"), "out")
	if err := os.MkdirAll(scratchOut, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratchOut, "report.txt"), []byte("artifact-body"), 0o644); err != nil {
		t.Fatal(err)
	}

	identity := datumState{
		PipelineVersion: 1, SpecCommit: "spec-1", TransformHash: "transform-1",
		ImageDigest: "sha256:" + strings.Repeat("d", 64), ExecConfigHash: "cfg-1",
	}
	mkDatum := func(hash string, size uint64) datumState {
		st := identity
		st.Hash = hash
		st.Outcome = stateSuccess
		st.InputFiles = []fileRef{{Path: "in.txt", Hash: inputSHA, Size: uint64(len("hello"))}}
		st.Files = []fileRef{{Path: "result.txt", Hash: hash, Size: size}}
		st.Tries = 1
		st.Started = oldStr
		st.Finished = oldStr
		return st
	}
	rec := &jobRec{
		ID: "job-1", Pipeline: "pipe", State: stateSuccess,
		Started: oldStr, ExecutionStarted: oldStr, Finished: oldStr,
		Version: 1, SpecCommit: "spec-1", Image: "alpine",
		Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"cpu"},
		InputCommits: []string{raw.ID}, InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		OutputCommit:  out.ID, DatumIDs: []string{"datum-a", "datum-b"}, Processed: 2,
		DatumResults: map[string]datumState{
			"datum-a": mkDatum(partA, 6),
			"datum-b": mkDatum(partB, 6),
		},
		ArtifactDeclarations: []client.ArtifactDeclaration{{Source: "out", Paths: []string{"report.txt"}}},
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save job: %v", err)
	}
	loaded, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatalf("load job: %v", err)
	}
	if loaded.Manifest == nil || len(loaded.Manifest.DatumResults) != 2 {
		t.Fatalf("persisted manifest missing datum results: %+v", loaded.Manifest)
	}
	logPath := d.logPath(rec.ID)
	traceTestWriteLog(t, logPath, "retained-before-retention")
	if err := os.Chtimes(logPath, old, old); err != nil {
		t.Fatal(err)
	}
	return &retentionEvidenceFixture{
		d: d, job: loaded, raw: raw, out: out,
		datumSHA:    map[string]string{"datum-a": partA, "datum-b": partB},
		finalSHA:    finalSHA,
		artifactDir: d.artifactJobDir(rec.ID),
		scratchOut:  scratchOut,
		logPath:     logPath,
	}
}

func (f *retentionEvidenceFixture) applyRetention(t *testing.T) {
	t.Helper()
	f.d.jobRetention = 24 * time.Hour
	f.d.jobViewRetention = 12 * time.Hour
	f.d.configureLogs(func(c *logConfig) { c.Retention = 24 * time.Hour })
	t.Setenv("SANDMAN_DELIVERY_RETENTION", "24h")
	now := time.Now().UTC()

	plan, err := f.d.retentionPlan(now)
	if err != nil {
		t.Fatalf("retention plan: %v", err)
	}
	removedLogs := false
	for _, c := range plan.Categories {
		switch c.Name {
		case "unreferenced_blobs":
			if c.Remove != 0 {
				t.Fatalf("retention plan would GC job manifest/datum evidence: %+v", c)
			}
		case "logs":
			if c.Remove == 1 {
				removedLogs = true
			}
		}
	}
	if !removedLogs {
		t.Fatalf("retention plan did not schedule old log for expiry: %+v", plan.Categories)
	}
	res, err := f.d.applyRetention(true, now)
	if err != nil {
		t.Fatalf("retention apply: %v", err)
	}
	if !res.Applied || len(res.Errors) != 0 {
		t.Fatalf("retention apply result = %+v", res)
	}
}

func TestRetentionApplyPreservesLineageManifestReplayAndArtifactEvidence(t *testing.T) {
	f := newRetentionEvidenceFixture(t)
	d := f.d
	h := traceTestHandler(d)
	var before client.DatasetTrace
	if code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &before); code != 200 {
		t.Fatalf("trace before retention status = %d", code)
	}
	if !before.Complete {
		t.Fatalf("trace before retention incomplete: gaps=%+v", before.Gaps)
	}

	f.applyRetention(t)

	// Job record, manifest, datum results, and per-datum blobs survive.
	loaded, err := d.loadJobRec(f.job.ID)
	if err != nil {
		t.Fatalf("job record removed by retention: %v", err)
	}
	if loaded.Manifest == nil || loaded.Manifest.ID == "" || len(loaded.Manifest.DatumResults) != 2 {
		t.Fatalf("manifest lost after retention: %+v", loaded.Manifest)
	}
	for datumID, sha := range f.datumSHA {
		if _, err := os.Stat(d.store.ObjectPath(sha)); err != nil {
			t.Fatalf("datum %s blob %s removed by retention: %v", datumID, sha, err)
		}
	}
	if _, err := os.Stat(d.store.ObjectPath(f.finalSHA)); err != nil {
		t.Fatalf("final output blob removed by retention: %v", err)
	}
	if _, err := os.Stat(f.scratchOut); !os.IsNotExist(err) {
		t.Fatalf("retention kept old scratch dir (err=%v)", err)
	}

	// Artifact manifests and blobs survive scratch pruning and GC.
	art, err := d.loadArtifactManifest(f.job.ID)
	if err != nil || art == nil || len(art.Artifacts) != 1 {
		t.Fatalf("artifact manifest after retention = %+v err=%v", art, err)
	}
	a := art.Artifacts[0]
	if a.Path != "report.txt" || !evidenceFileExists(d.artifactBlobPath(f.job.ID, a.Digest)) {
		t.Fatalf("artifact evidence lost after retention: %+v dir=%s", a, f.artifactDir)
	}

	// Lineage still reports complete manifest/job evidence.
	linHandler := datasetTestHandler(d)
	var lin client.DatasetLineage
	if code := datasetTestGet(t, linHandler, "/api/v1/datasets/lineage?repo=out&ref=master&filesLimit=100", &lin); code != 200 {
		t.Fatalf("lineage status = %d", code)
	}
	if !lin.Complete || lin.Truncated || len(lin.Gaps) != 0 || len(lin.Nodes) != 2 {
		t.Fatalf("lineage after retention = complete %t gaps %+v nodes %d", lin.Complete, lin.Gaps, len(lin.Nodes))
	}
	producer := lin.Nodes[0].ProducerJob
	if producer == nil || producer.Manifest == nil || len(producer.Manifest.DatumResults) != 2 {
		t.Fatalf("lineage lost manifest evidence: %+v", producer)
	}

	// Trace retains artifact/datum/manifest evidence and reports expired logs
	// explicitly rather than silently omitting them.
	var after client.DatasetTrace
	if code := traceTestGet(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &after); code != 200 {
		t.Fatalf("trace after retention status = %d", code)
	}
	if after.Artifact == nil || !after.Artifact.Present || after.Artifact.Hash != f.finalSHA {
		t.Fatalf("trace artifact after retention = %+v", after.Artifact)
	}
	if after.Datum == nil || len(after.DatumCandidates) != 2 || after.Job == nil || after.Job.Manifest == nil {
		t.Fatalf("trace lost datum/job evidence: datum=%+v candidates=%d job=%+v", after.Datum, len(after.DatumCandidates), after.Job)
	}
	if after.Logs.State != "expired" || after.Logs.Available || !hasTraceGap(after.Gaps, "logs_expired") {
		t.Fatalf("trace log expiry not explicit: logs=%+v gaps=%+v", after.Logs, after.Gaps)
	}
	if hasTraceGap(after.Gaps, "missing_artifact") || hasTraceGap(after.Gaps, "missing_manifest") ||
		hasTraceGap(after.Gaps, "missing_producer_job") {
		t.Fatalf("trace reports lost evidence after retention: gaps=%+v", after.Gaps)
	}

	// Failed-only replay can still carry the original immutable datum result.
	want := loaded.DatumResults["datum-a"].ExecutionIdentity()
	carried, out, err := datumplan.CarryResult(loaded, want, "datum-a")
	if err != nil {
		t.Fatalf("replay carry after retention: %v", err)
	}
	if !out.Verified || carried.Outcome != stateSuccess || len(carried.Files) != 1 ||
		carried.Files[0].Hash != f.datumSHA["datum-a"] {
		t.Fatalf("carried replay result after retention = %+v out=%+v", carried, out)
	}
	if !evidenceFileExists(d.store.ObjectPath(carried.Files[0].Hash)) {
		t.Fatal("replay carried datum blob missing after retention")
	}
}

func TestGCPlanAndSafeCollectionProtectManifestEvidence(t *testing.T) {
	f := newRetentionEvidenceFixture(t)
	d := f.d
	orphanSHA, err := d.store.WriteBlob([]byte("orphan-blob"))
	if err != nil {
		t.Fatal(err)
	}
	orphanPath := d.store.ObjectPath(orphanSHA)
	now := time.Now().UTC()
	plan, err := d.gcPlan(now)
	if err != nil {
		t.Fatalf("gcPlan: %v", err)
	}
	if !plan.ReclaimableKnown {
		t.Fatalf("gcPlan unexpectedly unknown: %+v", plan.Notes)
	}
	if len(plan.BlobCandidates) != 1 || plan.BlobCandidates[0].SHA != orphanSHA {
		t.Fatalf("gcPlan blob candidates = %+v, want only orphan %s", plan.BlobCandidates, orphanSHA)
	}
	if plan.Reachability.JobEvidence.Roots == 0 || plan.Reachability.JobEvidence.ProtectedObjects < 2 {
		t.Fatalf("gcPlan job evidence reachability = %+v", plan.Reachability.JobEvidence)
	}
	if err := d.collectGarbageSafe(); err != nil {
		t.Fatalf("collectGarbageSafe: %v", err)
	}
	if evidenceFileExists(orphanPath) {
		t.Fatal("GC kept unreferenced orphan blob")
	}
	for datumID, sha := range f.datumSHA {
		if !evidenceFileExists(d.store.ObjectPath(sha)) {
			t.Fatalf("GC removed datum %s manifest-only blob", datumID)
		}
	}
	if !evidenceFileExists(d.store.ObjectPath(f.finalSHA)) {
		t.Fatal("GC removed final output commit blob")
	}
	if art, err := d.loadArtifactManifest(f.job.ID); err != nil || art == nil || len(art.Artifacts) != 1 ||
		!evidenceFileExists(d.artifactBlobPath(f.job.ID, art.Artifacts[0].Digest)) {
		t.Fatalf("GC removed artifact evidence: %+v err=%v", art, err)
	}
}

func TestUnreadableJobEvidenceReportsExplicitGapAndBlocksGC(t *testing.T) {
	d := newHealthTestDaemon(t)
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "hello"}, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "combined"}, nil, []string{raw.ID})

	// Valid JSON with an output commit mapping but an invalid datumResults
	// shape: the producer is identifiable yet its evidence is unreadable.
	bad := `{"id":"job-bad","pipeline":"pipe","outputCommit":"` + out.ID + `","datumResults":"corrupt"}`
	jobDir := d.jobDir("job-bad")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "job.json"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	orphanSHA, err := d.store.WriteBlob([]byte("orphan-protected"))
	if err != nil {
		t.Fatal(err)
	}
	orphanPath := d.store.ObjectPath(orphanSHA)

	linHandler := datasetTestHandler(d)
	var lin client.DatasetLineage
	if code := datasetTestGet(t, linHandler, "/api/v1/datasets/lineage?repo=out&ref=master", &lin); code != 200 {
		t.Fatalf("lineage status = %d", code)
	}
	if lin.Complete {
		t.Fatalf("lineage with corrupt producer record reported complete: %+v", lin)
	}
	foundGap := false
	for _, g := range lin.Gaps {
		if g.Code == "unreadable_producer_job" && g.Subject == "job-bad" {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("lineage gaps = %+v, want unreadable_producer_job job-bad", lin.Gaps)
	}

	traceHandler := traceTestHandler(d)
	var tr client.DatasetTrace
	if code := traceTestGet(t, traceHandler, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt", &tr); code != 200 {
		t.Fatalf("trace status = %d", code)
	}
	if tr.Complete {
		t.Fatalf("trace with corrupt producer record reported complete: %+v", tr)
	}
	foundGap = false
	for _, g := range tr.Gaps {
		if g.Code == "unreadable_producer_job" && g.Subject == "job-bad" {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("trace gaps = %+v, want unreadable_producer_job job-bad", tr.Gaps)
	}

	now := time.Now().UTC()
	plan, err := d.gcPlan(now)
	if err != nil {
		t.Fatalf("gcPlan: %v", err)
	}
	if plan.ReclaimableKnown || len(plan.BlobCandidates) != 0 {
		t.Fatalf("gcPlan with corrupt job evidence = known %t candidates %+v", plan.ReclaimableKnown, plan.BlobCandidates)
	}
	if !strings.Contains(strings.Join(plan.Notes, " "), "job record(s) unreadable") {
		t.Fatalf("gcPlan notes missing unreadable evidence: %+v", plan.Notes)
	}
	rplan, err := d.retentionPlan(now)
	if err != nil {
		t.Fatalf("retentionPlan: %v", err)
	}
	for _, c := range rplan.Categories {
		if c.Name == "unreferenced_blobs" && (c.Remove != 0 || !strings.Contains(c.Detail, "deferred")) {
			t.Fatalf("retention blob category with corrupt evidence = %+v", c)
		}
	}
	if !strings.Contains(strings.Join(rplan.Notes, " "), "job record(s) unreadable") {
		t.Fatalf("retention plan notes missing unreadable evidence: %+v", rplan.Notes)
	}
	res, err := d.applyRetention(true, now)
	if err != nil {
		t.Fatalf("applyRetention: %v", err)
	}
	if res.Applied || !strings.Contains(strings.Join(res.Errors, " "), "refusing blob GC") {
		t.Fatalf("apply result with corrupt job evidence = %+v", res)
	}
	if !evidenceFileExists(orphanPath) {
		t.Fatal("retention apply deleted blob while job evidence was unreadable")
	}
	if err := d.collectGarbageSafe(); err == nil || !strings.Contains(err.Error(), "refusing blob GC") {
		t.Fatalf("collectGarbageSafe with corrupt job evidence error = %v", err)
	}
	if !evidenceFileExists(orphanPath) {
		t.Fatal("safe GC deleted blob while job evidence was unreadable")
	}
	rep, err := d.storageReport(now)
	if err != nil {
		t.Fatalf("storageReport: %v", err)
	}
	if rep.ReclaimableKnown {
		t.Fatal("storage report claims reclaimable blobs while job evidence is unreadable")
	}
}

func evidenceFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestInvalidProducerJSONUsesOutputIndexHint(t *testing.T) {
	d := newHealthTestDaemon(t)
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{"in.txt": "hello"}, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "combined"}, nil, []string{raw.ID})
	rec := &jobRec{
		ID: "job-corrupt-json", Pipeline: "pipe", State: stateSuccess, Started: now(), Finished: now(),
		InputCommits: []string{raw.ID}, OutputCommit: out.ID,
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		Worker: "worker-1", WorkerKind: "worker",
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	jobPath := filepath.Join(d.jobDir(rec.ID), "job.json")
	if err := os.WriteFile(jobPath, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	var lin client.DatasetLineage
	if code := datasetTestGet(t, datasetTestHandler(d), "/api/v1/datasets/lineage?repo=out&ref=master", &lin); code != 200 {
		t.Fatalf("lineage status = %d", code)
	}
	found := false
	for _, g := range lin.Gaps {
		if g.Code == "unreadable_producer_job" && g.Subject == rec.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("lineage gaps = %+v, want unreadable_producer_job for invalid JSON producer", lin.Gaps)
	}
}
