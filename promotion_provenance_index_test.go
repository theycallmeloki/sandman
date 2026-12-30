package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"sandman/client"
	jobrecord "sandman/internal/jobs/record"
	"sandman/internal/promotion"
	"sandman/internal/provenance"
	"sandman/internal/quality"
	"sandman/internal/store"
)

func TestPromotionPlanProvenanceUsesIndexWithoutHistoricalJobScan(t *testing.T) {
	d, h, base, source := promotionEligibilityFixture(t)
	_ = base
	job := promotionTestJobRec("job-indexed", "data", source.ID, "manifest-indexed", nil)
	promotionTestWriteJob(t, d, job)

	// Unrelated historical job records exist on disk; the promotion plan must
	// not enumerate them to resolve producer membership for the source.
	jobsRoot := filepath.Join(d.state, "jobs")
	tmpl := filepath.Join(d.state, "historical-template.json")
	hist, err := json.Marshal(&jobRec{
		ID: "historical", Pipeline: "data", State: stateSuccess, OutputCommit: "ffff0000ffff0000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpl, hist, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range 500 {
		dir := filepath.Join(jobsRoot, "hist-"+strconv.Itoa(i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(tmpl, filepath.Join(dir, "job.json")); err != nil {
			t.Fatal(err)
		}
	}

	before := promotionTestSnapshotState(t, d)
	d.runtime().jobHistoryListings.Store(0)
	d.runtime().provenanceRebuilds.Store(0)

	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if len(plan.Provenance.ProducerJobs) != 1 {
		t.Fatalf("producer jobs = %+v", plan.Provenance.ProducerJobs)
	}
	pj := plan.Provenance.ProducerJobs[0]
	if pj.JobID != job.ID || pj.Pipeline != "data" || pj.ManifestID != "manifest-indexed" {
		t.Fatalf("producer job = %+v", pj)
	}
	if n := d.runtime().jobHistoryListings.Load(); n != 0 {
		t.Fatalf("promotion plan scanned historical job index %d time(s)", n)
	}
	if n := d.runtime().provenanceRebuilds.Load(); n != 0 {
		t.Fatalf("promotion plan rebuilt provenance index %d time(s)", n)
	}
	after := promotionTestSnapshotState(t, d)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("promotion plan mutated state:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestPromotionProvenanceIndexedMatchesReconstruction(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"base.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{
		Writes:     map[string]string{"out.txt": "output"},
		Provenance: []string{"1111222233334444"},
	})

	// Valid producer in the output repository.
	jobA := promotionTestJobRec("job-a", "data", source.ID, "manifest-a", nil)
	promotionTestWriteJob(t, d, jobA)
	// Duplicate producer with no manifest evidence and a mismatched pipeline
	// hint (legacy fixture shape).
	jobB := promotionTestJobRec("job-b", "train", source.ID, "", nil)
	jobB.Manifest = nil
	promotionTestWriteJob(t, d, jobB)
	// Producer whose job record later becomes unreadable but still exposes its
	// minimal output identity.
	jobC := promotionTestJobRec("job-c", "train", source.ID, "manifest-c", nil)
	promotionTestWriteJob(t, d, jobC)
	if err := os.WriteFile(filepath.Join(d.jobDir(jobC.ID), "job.json"),
		[]byte(`{"id":"`+jobC.ID+`","pipeline":"train","outputCommit":"`+source.ID+`","version":"bad"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Retained protected quality evidence outlives a removed job record.
	jobD, _ := promotionTestQualityEvidenceJob(t, d, "job-d", "data", source.ID, true)
	if err := os.RemoveAll(d.jobDir(jobD.ID)); err != nil {
		t.Fatal(err)
	}

	sourceRec, err := d.store.LoadCommit("data", source.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, apiErr := d.promotionProvenance(sourceRec)
	if apiErr != nil {
		t.Fatalf("indexed promotion provenance: %+v", apiErr)
	}
	want := promotionReconstructProvenance(t, d, sourceRec)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("indexed provenance differs from reconstructed:\nindexed=%+v\nreconstructed=%+v", got, want)
	}
	if len(got.ProducerJobs) != 3 {
		t.Fatalf("producer jobs = %+v, want job-a, job-b and retained job-d", got.ProducerJobs)
	}
}

// promotionReconstructProvenance is the pre-index reference path: it scans
// historical job records and protected evidence to build the promotion
// provenance document. Tests compare it byte-for-byte against the indexed path.
func promotionReconstructProvenance(t *testing.T, d *daemon, sourceRec *store.CommitRec) client.PromotionProvenance {
	t.Helper()
	prov := client.PromotionProvenance{
		SourceCommit:       sourceRec.ID,
		RecordedProvenance: append([]string{}, sourceRec.Provenance...),
		ProducerJobs:       []client.PromotionProducerJob{},
		Unavailable:        []client.PromotionGap{},
	}
	gaps := []client.PromotionGap{}
	addGap := func(item, id, pipeline, reason string) {
		gaps = append(gaps, client.PromotionGap{Item: item, ID: id, Pipeline: pipeline, Reason: reason})
	}
	for _, id := range sourceRec.Provenance {
		if id == "" {
			continue
		}
		rec, err := d.store.LoadCommitByID(id)
		if err != nil {
			addGap("provenance_commit", id, "", "recorded provenance commit is unavailable")
			continue
		}
		if !rec.Finished {
			addGap("provenance_commit", id, rec.Branch, "recorded provenance commit is not finished")
		}
	}
	jobsDir := filepath.Join(d.state, "jobs")
	entries, err := os.ReadDir(jobsDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	seenProducerJobs := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dirID := e.Name()
		b, err := os.ReadFile(filepath.Join(jobsDir, dirID, "job.json"))
		if err != nil {
			continue
		}
		rec, derr := jobrecord.Decode(b)
		if derr != nil {
			var minimal struct {
				OutputCommit string `json:"outputCommit"`
				Pipeline     string `json:"pipeline"`
			}
			if json.Unmarshal(b, &minimal) == nil && minimal.OutputCommit == sourceRec.ID {
				addGap("job_record", dirID, minimal.Pipeline, "producing job record is unreadable")
			}
			continue
		}
		if rec.OutputCommit != sourceRec.ID {
			continue
		}
		jobID := rec.ID
		if jobID == "" {
			jobID = dirID
		}
		seenProducerJobs[jobID] = true
		planHash := rec.ExecutionPlanHash
		if planHash == "" && rec.ExecutionPlan != nil {
			planHash = rec.ExecutionPlan.IdentityHash()
		}
		bindings := []client.PromotionInputBinding{}
		if len(rec.InputBindings) > 0 {
			for _, b := range rec.InputBindings {
				p := append([]int{}, b.Path...)
				if p == nil {
					p = []int{}
				}
				bindings = append(bindings, client.PromotionInputBinding{
					Path: p, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
				})
			}
		} else if rec.Input != nil {
			manifestInputs, berr := d.lineageBindings(rec)
			if berr != nil {
				addGap("input_bindings", jobID, rec.Pipeline, "input bindings could not be reconstructed")
			}
			for _, b := range manifestInputs {
				p := append([]int{}, b.Path...)
				if p == nil {
					p = []int{}
				}
				bindings = append(bindings, client.PromotionInputBinding{
					Path: p, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
				})
			}
		}
		inputCommits := append([]string{}, rec.InputCommits...)
		if inputCommits == nil {
			inputCommits = []string{}
		}
		manifestAvailable := rec.Manifest != nil
		manifestID := ""
		if manifestAvailable {
			manifestID = rec.Manifest.ID
		} else {
			addGap("manifest", jobID, rec.Pipeline, "producing job manifest is unavailable")
		}
		image := rec.Image
		var digest *string
		if rec.ImageDigest != nil {
			digest = new(*rec.ImageDigest)
		}
		if rec.Manifest != nil {
			if image == "" {
				image = rec.Manifest.Image
			}
			if digest == nil && rec.Manifest.ImageDigest != nil {
				digest = new(*rec.Manifest.ImageDigest)
			}
		}
		if image == "" && rec.Transform != nil {
			image = rec.Transform.Image
		}
		execIdentityKey := ""
		if rec.ExecutionIdentity != nil {
			execIdentityKey = rec.ExecutionIdentity.Key()
		}
		qualitySummaryState := ""
		if rec.Quality != nil {
			qualitySummaryState = rec.Quality.State
		}
		prov.ProducerJobs = append(prov.ProducerJobs, client.PromotionProducerJob{
			JobID:                   jobID,
			Pipeline:                rec.Pipeline,
			PipelineVersion:         rec.Version,
			SpecCommit:              rec.SpecCommit,
			ExecutionPlanHash:       planHash,
			ExecutionIdentityKey:    execIdentityKey,
			ManifestID:              manifestID,
			ManifestAvailable:       manifestAvailable,
			State:                   rec.State,
			OutputCommit:            rec.OutputCommit,
			Image:                   image,
			ImageDigest:             digest,
			InputBindings:           bindings,
			InputCommits:            inputCommits,
			Finished:                rec.Finished,
			Datums:                  jobrecord.PromotionDatumCounts(rec),
			PartialOutput:           jobrecord.PartialOutput(rec),
			Eligible:                true,
			BlockingReasons:         []string{},
			QualityState:            qualitySummaryState,
			QualityContract:         quality.ToPromotionContract(rec.QualityContract),
			ProducerRecordAvailable: true,
		})
	}
	if entries, err := os.ReadDir(filepath.Join(jobsDir, quality.ProtectedReportDir)); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			jobID := strings.TrimSuffix(e.Name(), ".json")
			if jobID == "" || seenProducerJobs[jobID] {
				continue
			}
			rep, rerr := quality.LoadProtectedReport(d.state, jobID)
			if rerr != nil || rep.Contract == nil || rep.Contract.OutputCommit != sourceRec.ID {
				continue
			}
			c := rep.Contract
			addGap("job_record", jobID, c.Pipeline, "producing job record is unavailable; retained quality evidence exists")
			prov.ProducerJobs = append(prov.ProducerJobs, client.PromotionProducerJob{
				JobID:                jobID,
				Pipeline:             c.Pipeline,
				PipelineVersion:      c.PipelineVersion,
				SpecCommit:           c.SpecCommit,
				ExecutionPlanHash:    c.ExecutionPlanHash,
				ExecutionIdentityKey: c.ExecutionIdentityKey,
				ManifestID:           "",
				ManifestAvailable:    false,
				State:                "missing",
				OutputCommit:         sourceRec.ID,
				InputBindings:        []client.PromotionInputBinding{},
				InputCommits:         []string{},
				Eligible:             false,
				BlockingReasons:      []string{"manifest_missing", "producer_state_missing"},
				QualityState:         c.Outcome,
				QualityContract:      quality.ToPromotionContract(c),
			})
		}
	}
	sort.Slice(prov.ProducerJobs, func(i, j int) bool {
		if prov.ProducerJobs[i].JobID != prov.ProducerJobs[j].JobID {
			return prov.ProducerJobs[i].JobID < prov.ProducerJobs[j].JobID
		}
		return prov.ProducerJobs[i].Pipeline < prov.ProducerJobs[j].Pipeline
	})
	prov.Unavailable = promotion.NormalizeGaps(gaps)
	prov.Complete = len(prov.Unavailable) == 0
	return prov
}

func TestPromotionProvenanceVerifiesFreshnessAndRepairsCorruptIndex(t *testing.T) {
	d, h, _, source := promotionEligibilityFixture(t)
	job := promotionTestJobRec("job-fresh", "data", source.ID, "manifest-v1", nil)
	promotionTestWriteJob(t, d, job)

	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", code, raw)
	}
	if pj := promotionTestDecodePlan(t, raw).Provenance.ProducerJobs[0]; pj.ManifestID != "manifest-v1" {
		t.Fatalf("initial manifestId = %q", pj.ManifestID)
	}

	// Out-of-band authoritative job update (crash before observer): the plan
	// must verify anchors and return the fresh projection, not stale index data.
	job.Manifest.ID = "manifest-v2"
	rawJob, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.jobDir(job.ID), "job.json"), rawJob, 0o644); err != nil {
		t.Fatal(err)
	}
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("fresh plan status = %d body=%s", code, raw)
	}
	if pj := promotionTestDecodePlan(t, raw).Provenance.ProducerJobs[0]; pj.ManifestID != "manifest-v2" {
		t.Fatalf("fresh manifestId = %q, want manifest-v2", pj.ManifestID)
	}

	// Corrupt derived index: a promotion plan rebuilds deterministically and
	// returns the same verified projection.
	if err := os.WriteFile(d.provenanceIndexPath(), []byte("{not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("corrupt-index plan status = %d body=%s", code, raw)
	}
	if pj := promotionTestDecodePlan(t, raw).Provenance.ProducerJobs[0]; pj.ManifestID != "manifest-v2" {
		t.Fatalf("post-repair manifestId = %q, want manifest-v2", pj.ManifestID)
	}
	entries, err := provenance.DecodeFile(d.provenanceIndexPath())
	if err != nil {
		t.Fatalf("provenance index not repaired: %v", err)
	}
	if e, ok := entries[provenance.Key("data", source.ID)]; !ok || len(e.Producers) != 1 || e.Producers[0].JobID != job.ID {
		t.Fatalf("repaired provenance entry = %+v ok=%v", e, ok)
	}
}

func TestPromotionProvenanceIndexUnavailableReturnsExplicitError(t *testing.T) {
	d, h, _, source := promotionEligibilityFixture(t)
	job := promotionTestJobRec("job-error", "data", source.ID, "manifest-error", nil)
	promotionTestWriteJob(t, d, job)

	if err := os.RemoveAll(filepath.Join(d.state, "indexes")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.state, "indexes"), []byte("blocked"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusInternalServerError {
		t.Fatalf("blocked index status = %d body=%s", code, raw)
	}
	body := promotionTestDecodeErr(t, raw)
	if body.Code != "internal_error" || body.Error == "" {
		t.Fatalf("blocked index error = %+v", body)
	}
}
