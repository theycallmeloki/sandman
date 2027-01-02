package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/migrations"
	"sandman/internal/provenance"
	"sandman/internal/quality"
	"sandman/internal/store"
)

func newProvDaemon(t *testing.T, state string) (*daemon, *store.Store) {
	t.Helper()
	if state == "" {
		state = t.TempDir()
	}
	st := store.New(state)
	d := &daemon{
		state:   state,
		name:    "prov-test",
		store:   st,
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	d.runtime()
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return d, st
}

func runProvPipeline(t *testing.T, d *daemon, st *store.Store, name, qualityJSON string, files map[string]string) (*jobRec, client.Commit) {
	t.Helper()
	src := "src-" + name
	if err := st.CreateRepo(src); err != nil {
		t.Fatalf("create repo %s: %v", src, err)
	}
	input := ibCommit(t, st, src, "master", files)
	p := client.Pipeline{
		Name: name,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf hello > "$OUT/result.txt"`},
		},
		Input:   &client.Input{Name: "src", Repo: src, Branch: "master", Glob: "/*"},
		Quality: json.RawMessage(qualityJSON),
	}
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, name, input, nil)
	waitTerminalDeliveries(t, d)
	if !terminalJobState(job.State) {
		t.Fatalf("job %s never terminal: %+v", job.ID, job)
	}
	if job.OutputCommit == "" {
		t.Fatalf("job %s has no output commit: %+v", job.ID, job)
	}
	return job, input
}

func waitProvIndexEntry(t *testing.T, d *daemon, repo, commit string) provenance.Entry {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	path := d.provenanceIndexPath()
	var lastErr error
	for time.Now().Before(deadline) {
		entries, err := provenance.DecodeFile(path)
		if err == nil {
			if e, ok := entries[provenance.Key(repo, commit)]; ok && e.RecordHash != "" {
				return e
			}
		} else {
			lastErr = err
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("provenance index %s never contained %s/%s (last decode error: %v)", path, repo, commit, lastErr)
	return provenance.Entry{}
}

func hasProvGap(e provenance.Entry, code string) bool {
	for _, g := range e.Gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}

func hasProvReason(reasons []provenance.Reason, code string) bool {
	for _, r := range reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

func TestProvenanceIndexWritesOnTerminalPublicationAndQualityChanges(t *testing.T) {
	d, st := newProvDaemon(t, "")
	passJob, _ := runProvPipeline(t, d, st, "prov-pass", `{"minFiles":1}`, map[string]string{"a.txt": "one"})
	passEntry := waitProvIndexEntry(t, d, "prov-pass", passJob.OutputCommit)
	if passEntry.Repo != "prov-pass" || passEntry.Commit != passJob.OutputCommit {
		t.Fatalf("entry identity = %s/%s", passEntry.Repo, passEntry.Commit)
	}
	if len(passEntry.Producers) != 1 || passEntry.Producers[0].JobID != passJob.ID || passEntry.Producers[0].Kind != "job" {
		t.Fatalf("entry producers = %+v", passEntry.Producers)
	}
	if passEntry.Classification != provenance.ClassificationProductionReady || !passEntry.ProductionEligible {
		t.Fatalf("pass entry classification = %s eligible=%v gaps=%+v reasons=%+v", passEntry.Classification, passEntry.ProductionEligible, passEntry.Gaps, passEntry.Reasons)
	}
	if passEntry.AssessmentOrigin != provenance.OriginPersisted || len(passEntry.AssessmentIDs) != 1 || len(passEntry.AssessmentHashes) != 1 {
		t.Fatalf("pass assessment aggregate = origin=%s ids=%v hashes=%v", passEntry.AssessmentOrigin, passEntry.AssessmentIDs, passEntry.AssessmentHashes)
	}
	if passEntry.Producers[0].Quality.EvidenceState != "passed" || !passEntry.Producers[0].Quality.ReportAvailable {
		t.Fatalf("pass quality = %+v", passEntry.Producers[0].Quality)
	}
	if !passEntry.Complete || len(passEntry.Gaps) != 0 {
		t.Fatalf("pass entry complete=%v gaps=%+v", passEntry.Complete, passEntry.Gaps)
	}
	if passEntry.CommitRecord.ManagedJobID != passJob.ID || passEntry.CommitRecord.Lifecycle != "finished" || !passEntry.CommitRecord.Finished {
		t.Fatalf("pass commit record = %+v", passEntry.CommitRecord)
	}
	if passEntry.EvidenceDigests.Commit == nil || len(passEntry.EvidenceDigests.Producers) != 1 {
		t.Fatalf("pass evidence digests = %+v", passEntry.EvidenceDigests)
	}
	if pd := passEntry.EvidenceDigests.Producers[0]; pd.Job == nil || pd.Assessment == nil || pd.QualityReport == nil || pd.PipelineVersion == nil {
		t.Fatalf("producer digests missing anchors: %+v", pd)
	}
	// Header and line format are durable and verifiable.
	raw, err := os.ReadFile(d.provenanceIndexPath())
	if err != nil {
		t.Fatal(err)
	}
	var hdr provenance.Header
	firstLine, _, _ := strings.Cut(string(raw), "\n")
	if err := json.Unmarshal([]byte(firstLine), &hdr); err != nil {
		t.Fatalf("decode index header: %v", err)
	}
	if hdr != provenance.CurrentHeader() {
		t.Fatalf("header = %+v, want %+v", hdr, provenance.CurrentHeader())
	}

	// A terminal quality rejection updates its own revision entry without
	// disturbing the passing revision.
	failJob, _ := runProvPipeline(t, d, st, "prov-fail", `{"requiredPaths":["missing.txt"],"quarantine":{"enabled":false}}`, map[string]string{"a.txt": "two"})
	failEntry := waitProvIndexEntry(t, d, "prov-fail", failJob.OutputCommit)
	if failEntry.Classification != provenance.ClassificationQualityRejected || failEntry.ProductionEligible {
		t.Fatalf("failed quality entry = %s eligible=%v", failEntry.Classification, failEntry.ProductionEligible)
	}
	if !hasProvReason(failEntry.Reasons, "quality_rejected") {
		t.Fatalf("failed quality reasons = %+v, want quality_rejected", failEntry.Reasons)
	}
	if failEntry.Producers[0].Quality.EvidenceState != "failed" {
		t.Fatalf("failed quality evidence = %+v", failEntry.Producers[0].Quality)
	}
	againPass := waitProvIndexEntry(t, d, "prov-pass", passJob.OutputCommit)
	if againPass.RecordHash != passEntry.RecordHash {
		t.Fatal("unrelated quality rejection changed an existing revision entry")
	}

	// Lookup returns the query contract from the index.
	rev, err := d.LookupProvenance(context.Background(), "prov-pass", passJob.OutputCommit, provenance.LookupOptions{})
	if err != nil {
		t.Fatalf("lookup pass: %v", err)
	}
	if rev.SchemaVersion != provenance.SchemaVersion || !rev.Found || rev.External ||
		rev.Classification != provenance.ClassificationProductionReady || len(rev.Producers) != 1 {
		t.Fatalf("lookup revision = %+v", rev)
	}
}

func TestProvenanceIndexRestartRebuildAndLegacyBackfill(t *testing.T) {
	state := t.TempDir()
	d1, st := newProvDaemon(t, state)
	job, _ := runProvPipeline(t, d1, st, "prov-restart", `{"minFiles":1}`, map[string]string{"a.txt": "one"})
	entry := waitProvIndexEntry(t, d1, "prov-restart", job.OutputCommit)
	path := d1.provenanceIndexPath()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Restart: the valid durable index is loaded at startup and a lookup
	// returns the same projection without rewriting the file.
	d2, _ := newProvDaemon(t, state)
	d2.loadProvenanceIndexAtStartup()
	st2, err := d2.ProvenanceStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st2.SchemaVersion != provenance.SchemaVersion || !st2.Valid || st2.NeedsRebuild || st2.Entries != 1 {
		t.Fatalf("restart status = %+v", st2)
	}
	rev, err := d2.LookupProvenance(context.Background(), "prov-restart", job.OutputCommit, provenance.LookupOptions{})
	if err != nil {
		t.Fatalf("restart lookup: %v", err)
	}
	if !rev.Found || rev.CommitRecord.ManagedJobID != job.ID || len(rev.Producers) != 1 ||
		rev.Producers[0].JobID != job.ID || rev.Classification != provenance.ClassificationProductionReady {
		t.Fatalf("restart lookup revision = %+v", rev)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("fresh restart lookup rewrote a valid index")
	}

	// Explicit rebuild is deterministic and byte-identical across runs.
	res1, err := d2.RebuildProvenance(context.Background())
	if err != nil {
		t.Fatalf("rebuild 1: %v", err)
	}
	b1, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	res2, err := d2.RebuildProvenance(context.Background())
	if err != nil {
		t.Fatalf("rebuild 2: %v", err)
	}
	b2, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if res1.Entries != 1 || res2.Entries != 1 || res1.SchemaVersion != provenance.SchemaVersion {
		t.Fatalf("rebuild results = %+v / %+v", res1, res2)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatal("deterministic rebuild produced different bytes")
	}
	rebuilt, err := provenance.DecodeFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt[provenance.Key("prov-restart", job.OutputCommit)].RecordHash != entry.RecordHash {
		t.Fatal("rebuilt entry recordHash differs from hooked entry")
	}

	// Missing index is a derived-state migration/backfill: remove it, run
	// the authoritative metadata migration pass (no rewrite or version bump
	// for indexes), then the first lookup lazily rebuilds from authoritative
	// records without changing them.
	authBefore := snapshotAuthoritativeState(t, state)
	if err := os.RemoveAll(filepath.Join(state, "indexes")); err != nil {
		t.Fatal(err)
	}
	if _, err := migrations.Apply(state, migrations.Options{}); err != nil {
		t.Fatalf("metadata migration with legacy missing index: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("metadata migration created derived provenance index (err=%v)", err)
	}
	if got := snapshotAuthoritativeState(t, state); !equalStringMaps(authBefore, got) {
		t.Fatal("metadata migration rewrote authoritative records")
	}
	d3, _ := newProvDaemon(t, state)
	d3.loadProvenanceIndexAtStartup() // missing derived index must not fail startup
	rev3, err := d3.LookupProvenance(context.Background(), "prov-restart", job.OutputCommit, provenance.LookupOptions{})
	if err != nil {
		t.Fatalf("lazy backfill lookup: %v", err)
	}
	if !rev3.Found || len(rev3.Producers) != 1 || rev3.Producers[0].JobID != job.ID {
		t.Fatalf("backfilled revision = %+v", rev3)
	}
	if got := snapshotAuthoritativeState(t, state); !equalStringMaps(authBefore, got) {
		t.Fatal("lazy provenance backfill rewrote authoritative records")
	}
	backfilled, err := provenance.DecodeFile(path)
	if err != nil {
		t.Fatalf("decode backfilled index: %v", err)
	}
	if backfilled[provenance.Key("prov-restart", job.OutputCommit)].RecordHash != entry.RecordHash {
		t.Fatal("backfilled entry differs from original projection")
	}
}

func TestProvenanceIndexCorruptionRecovery(t *testing.T) {
	d, st := newProvDaemon(t, "")
	job, _ := runProvPipeline(t, d, st, "prov-corrupt", `{"minFiles":1}`, map[string]string{"a.txt": "one"})
	entry := waitProvIndexEntry(t, d, "prov-corrupt", job.OutputCommit)
	path := d.provenanceIndexPath()
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(original), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("index lines = %d", len(lines))
	}
	wrongVersion := `{"format":"sandman.provenance.index","version":2,"projectionVersion":1,"classifierRulesVersion":1}`
	wrongProjection := `{"format":"sandman.provenance.index","version":1,"projectionVersion":2,"classifierRulesVersion":1}`
	badChecksum := corruptCRCLine(t, lines[1])
	cases := map[string]func() error{
		"missing": func() error { return os.Remove(path) },
		"torn-line": func() error {
			return os.WriteFile(path, append(append([]byte{}, original...), []byte(`{"crc":`)...), 0o644)
		},
		"bad-json":         func() error { return os.WriteFile(path, []byte("{not json\n"), 0o644) },
		"bad-checksum":     func() error { return os.WriteFile(path, []byte(lines[0]+"\n"+badChecksum+"\n"), 0o644) },
		"wrong-version":    func() error { return os.WriteFile(path, []byte(wrongVersion+"\n"+lines[1]+"\n"), 0o644) },
		"wrong-projection": func() error { return os.WriteFile(path, []byte(wrongProjection+"\n"+lines[1]+"\n"), 0o644) },
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			if err := corrupt(); err != nil {
				t.Fatal(err)
			}
			rev, err := d.LookupProvenance(context.Background(), "prov-corrupt", job.OutputCommit, provenance.LookupOptions{})
			if err != nil {
				t.Fatalf("lookup after %s corruption: %v", name, err)
			}
			if !rev.Found || len(rev.Producers) != 1 || rev.Producers[0].JobID != job.ID {
				t.Fatalf("lookup revision after %s corruption = %+v", name, rev)
			}
			entries, err := provenance.DecodeFile(path)
			if err != nil {
				t.Fatalf("index not repaired after %s corruption: %v", name, err)
			}
			repaired := entries[provenance.Key("prov-corrupt", job.OutputCommit)]
			if repaired.RecordHash != entry.RecordHash {
				t.Fatalf("repaired entry recordHash = %s, want %s", repaired.RecordHash, entry.RecordHash)
			}
			st, err := d.ProvenanceStatus(context.Background())
			if err != nil || !st.Valid || st.NeedsRebuild {
				t.Fatalf("status after %s repair = %+v err=%v", name, st, err)
			}
		})
	}

	// Corrupt authoritative producer record: the lookup repairs the entry to
	// an explicit job_record_unreadable gap, never trusting stale evidence or
	// silently reporting no producer.
	t.Run("corrupt-job-record", func(t *testing.T) {
		jobPath := filepath.Join(d.jobDir(job.ID), "job.json")
		if err := os.WriteFile(jobPath, []byte(`{"id":`), 0o644); err != nil {
			t.Fatal(err)
		}
		rev, err := d.LookupProvenance(context.Background(), "prov-corrupt", job.OutputCommit, provenance.LookupOptions{})
		if err != nil {
			t.Fatalf("lookup corrupt job: %v", err)
		}
		if rev.Complete || rev.Classification != provenance.ClassificationUnverified {
			t.Fatalf("corrupt job revision = complete=%v classification=%s gaps=%+v", rev.Complete, rev.Classification, rev.Gaps)
		}
		found := false
		for _, g := range rev.Gaps {
			if g.Code == provenance.GapJobRecordUnreadable {
				found = true
			}
		}
		if !found {
			t.Fatalf("corrupt job gaps = %+v, want %s", rev.Gaps, provenance.GapJobRecordUnreadable)
		}
		if len(rev.Producers) != 1 || rev.Producers[0].State != "unavailable" {
			t.Fatalf("corrupt job producers = %+v", rev.Producers)
		}
		// Rebuild also keeps the explicit gap from the assessment candidate.
		if _, err := d.RebuildProvenance(context.Background()); err != nil {
			t.Fatalf("rebuild with corrupt job: %v", err)
		}
		entries, err := provenance.DecodeFile(path)
		if err != nil {
			t.Fatal(err)
		}
		rebuilt, ok := entries[provenance.Key("prov-corrupt", job.OutputCommit)]
		if !ok || !hasProvGap(rebuilt, provenance.GapJobRecordUnreadable) || rebuilt.Complete {
			t.Fatalf("rebuilt corrupt-job entry = %+v ok=%v", rebuilt, ok)
		}
	})
}

func corruptCRCLine(t *testing.T, line string) string {
	t.Helper()
	var env struct {
		CRC     uint32          `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		t.Fatalf("decode index line: %v", err)
	}
	b, err := json.Marshal(struct {
		CRC     uint32          `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}{CRC: env.CRC ^ 1, Payload: env.Payload})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestProvenanceLookupRepairsStaleEvidenceAndTracksDeletion(t *testing.T) {
	d, st := newProvDaemon(t, "")
	job, _ := runProvPipeline(t, d, st, "prov-stale", `{"minFiles":1}`, map[string]string{"a.txt": "one"})
	before := waitProvIndexEntry(t, d, "prov-stale", job.OutputCommit)
	path := d.provenanceIndexPath()

	// Out-of-band artifact manifest write (simulating a crash before the
	// observer ran) makes the entry stale; the next lookup repairs it.
	manifest := client.JobArtifacts{
		SchemaVersion: client.ArtifactSchemaVersion,
		JobID:         job.ID,
		OutputCommit:  job.OutputCommit,
		Artifacts:     []client.JobArtifact{},
	}
	mb, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(d.artifactManifestPath(job.ID)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.artifactManifestPath(job.ID), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	rev, err := d.LookupProvenance(context.Background(), "prov-stale", job.OutputCommit, provenance.LookupOptions{})
	if err != nil {
		t.Fatalf("lookup stale artifact: %v", err)
	}
	if len(rev.Producers) != 1 || !rev.Producers[0].Artifacts.ManifestAvailable || rev.Producers[0].Artifacts.ManifestDigest == nil {
		t.Fatalf("repaired artifact producer = %+v", rev.Producers)
	}
	repaired := waitProvIndexEntry(t, d, "prov-stale", job.OutputCommit)
	if repaired.RecordHash == before.RecordHash {
		t.Fatal("artifact evidence change did not update the index entry")
	}
	if pd := repaired.EvidenceDigests.Producers[0]; pd.ArtifactManifest == nil {
		t.Fatalf("artifact digest not recorded: %+v", pd)
	}

	// Out-of-band quality report change (tampered evidence) is detected by
	// the raw digest anchor and re-projected into the entry.
	reportPath := quality.ReportPath(d.jobDir(job.ID))
	rb, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, append(rb, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LookupProvenance(context.Background(), "prov-stale", job.OutputCommit, provenance.LookupOptions{}); err != nil {
		t.Fatalf("lookup stale quality: %v", err)
	}
	afterQuality := waitProvIndexEntry(t, d, "prov-stale", job.OutputCommit)
	wantDigest := provenanceDigestBytes(append(rb, '\n'))
	if pd := afterQuality.EvidenceDigests.Producers[0]; pd.QualityReport == nil || *pd.QualityReport != wantDigest {
		t.Fatalf("quality report digest = %+v, want %s", pd.QualityReport, wantDigest)
	}
	newerRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(newerRaw) == 0 {
		t.Fatal("index file empty after repairs")
	}

	// Explicit job deletion removes the producer from the revision entry.
	if err := d.deleteJob(job.ID); err != nil {
		t.Fatalf("delete job: %v", err)
	}
	entries, err := provenance.DecodeFile(path)
	if err != nil {
		t.Fatal(err)
	}
	deleted := entries[provenance.Key("prov-stale", job.OutputCommit)]
	if len(deleted.Producers) != 0 {
		t.Fatalf("deleted job still listed as producer: %+v", deleted.Producers)
	}
	if !hasProvGap(deleted, provenance.GapMissingProducerJob) || deleted.Complete {
		t.Fatalf("deleted job entry = gaps=%+v complete=%v", deleted.Gaps, deleted.Complete)
	}
	// Repo deletion removes all indexed entries for the repository.
	job2, _ := runProvPipeline(t, d, st, "prov-repo-del", `{"minFiles":1}`, map[string]string{"b.txt": "two"})
	waitProvIndexEntry(t, d, "prov-repo-del", job2.OutputCommit)
	if err := st.DeleteRepo("prov-repo-del", true); err != nil {
		t.Fatalf("delete repo with provenance entries: %v", err)
	}
	entries, err = provenance.DecodeFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := entries[provenance.Key("prov-repo-del", job2.OutputCommit)]; ok {
		t.Fatal("deleted repository entry remains in provenance index")
	}
}

func TestProvenanceIndexWriteFailureDoesNotFailAuthoritativeWrites(t *testing.T) {
	state := t.TempDir()
	// Block the derived-index directory with a regular file: every index
	// write fails, yet authoritative job/commit/assessment writes succeed.
	if err := os.WriteFile(filepath.Join(state, "indexes"), []byte("blocked"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, st := newProvDaemon(t, state)
	job, _ := runProvPipeline(t, d, st, "prov-blocked", `{"minFiles":1}`, map[string]string{"a.txt": "one"})
	if job.State != stateSuccess || job.OutputCommit == "" {
		t.Fatalf("authoritative job save failed when derived index was blocked: %+v", job)
	}
	if _, err := os.Stat(d.provenanceIndexPath()); err == nil {
		t.Fatal("provenance index unexpectedly exists behind blocked directory")
	}
	if _, _, err := assessment.Load(assessment.Root(d.state), job.ID); err != nil {
		t.Fatalf("authoritative assessment missing after blocked index write: %v", err)
	}
	// Remove the blocker: the next lookup rebuilds the derived index from
	// the authoritative records.
	if err := os.Remove(filepath.Join(state, "indexes")); err != nil {
		t.Fatal(err)
	}
	rev, err := d.LookupProvenance(context.Background(), "prov-blocked", job.OutputCommit, provenance.LookupOptions{})
	if err != nil {
		t.Fatalf("lookup after unblocking index: %v", err)
	}
	if !rev.Found || len(rev.Producers) != 1 || rev.Producers[0].JobID != job.ID {
		t.Fatalf("rebuilt lookup revision = %+v", rev)
	}
	if _, err := os.Stat(d.provenanceIndexPath()); err != nil {
		t.Fatalf("provenance index not rebuilt after unblocking: %v", err)
	}
}

func TestProvenanceHTTPStatusLookupRebuild(t *testing.T) {
	d, st := newProvDaemon(t, "")
	job, _ := runProvPipeline(t, d, st, "prov-http", `{"minFiles":1}`, map[string]string{"a.txt": "one"})
	waitProvIndexEntry(t, d, "prov-http", job.OutputCommit)
	mux := http.NewServeMux()
	d.registerProvenanceRoutes(mux)

	getJSON := func(method, target string) (int, []byte) {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr.Code, rr.Body.Bytes()
	}
	code, body := getJSON(http.MethodGet, "/api/v1/provenance/status")
	if code != http.StatusOK {
		t.Fatalf("status code=%d body=%s", code, body)
	}
	var stResp provenance.StatusResponse
	if err := json.Unmarshal(body, &stResp); err != nil {
		t.Fatal(err)
	}
	if stResp.SchemaVersion != provenance.SchemaVersion || !stResp.Valid || stResp.Entries == 0 {
		t.Fatalf("status response = %+v", stResp)
	}
	code, body = getJSON(http.MethodGet, "/api/v1/repos/prov-http/commits/"+job.OutputCommit+"/provenance")
	if code != http.StatusOK {
		t.Fatalf("lookup code=%d body=%s", code, body)
	}
	var rev provenance.RevisionProvenance
	if err := json.Unmarshal(body, &rev); err != nil {
		t.Fatal(err)
	}
	if rev.SchemaVersion != provenance.SchemaVersion || !rev.Found || rev.Classification != provenance.ClassificationProductionReady {
		t.Fatalf("lookup response = %+v", rev)
	}
	code, body = getJSON(http.MethodPost, "/api/v1/provenance/rebuild")
	if code != http.StatusOK {
		t.Fatalf("rebuild code=%d body=%s", code, body)
	}
	var rb provenance.RebuildResponse
	if err := json.Unmarshal(body, &rb); err != nil {
		t.Fatal(err)
	}
	if rb.SchemaVersion != provenance.SchemaVersion || rb.Entries == 0 {
		t.Fatalf("rebuild response = %+v", rb)
	}
	if code, _ := getJSON(http.MethodGet, "/api/v1/repos/prov-http/commits/not-a-commit/provenance"); code != http.StatusBadRequest {
		t.Fatalf("invalid commit status = %d, want 400", code)
	}
	if code, _ := getJSON(http.MethodGet, "/api/v1/repos/prov-http/commits/ffffffffffffffff/provenance"); code != http.StatusNotFound {
		t.Fatalf("missing commit status = %d, want 404", code)
	}
}

func snapshotAuthoritativeState(t *testing.T, state string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, root := range []string{"jobs", "repos", "pipelines", "assessments", "artifacts"} {
		base := filepath.Join(state, root)
		_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(state, p)
			if rerr != nil {
				return nil
			}
			b, berr := os.ReadFile(p)
			if berr != nil {
				return nil
			}
			out[filepath.ToSlash(rel)] = string(b)
			return nil
		})
	}
	return out
}

func equalStringMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
