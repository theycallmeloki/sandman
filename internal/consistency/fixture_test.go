package consistency

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/publication"
)

const (
	fxInputCommit  = "1111111111111111"
	fxOutputCommit = "2222222222222222"
	fxSpecCommit   = "3333333333333333"
	fxJobID        = "job-1"
	fxPipeline     = "pipe"
	fxInputRepo    = "data"
	fxDeliveryKey  = ""
)

func shaHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func objectRel(sha string) string {
	return "repos/.objects/" + sha[:2] + "/" + sha[2:]
}

func validFixture(t *testing.T) map[string]string {
	t.Helper()
	data := "hello"
	out := "world"
	dataSHA := shaHex(data)
	outSHA := shaHex(out)
	specSHA := shaHex("{}")

	pipeline := client.Pipeline{
		Name:         fxPipeline,
		OutputBranch: "master",
		Input:        &client.Input{Repo: fxInputRepo, Glob: "*"},
		Transform:    &client.Transform{Cmd: []string{"true"}},
	}
	pipelineRec := map[string]any{
		"pipeline":   pipeline,
		"state":      "running",
		"version":    1,
		"specCommit": fxSpecCommit,
	}

	manifest := client.ReproducibilityManifest{
		SchemaVersion:       client.ManifestSchemaVersion,
		JobID:               fxJobID,
		Pipeline:            fxPipeline,
		PipelineVersion:     1,
		PipelineVersionRef:  fxSpecCommit,
		State:               "success",
		InputBindingVersion: 1,
		Inputs: []client.ManifestInput{
			{Key: "data", Repo: fxInputRepo, Branch: "master", Commit: fxInputCommit},
		},
		InputCommits: []string{fxInputCommit},
		OutputCommit: fxOutputCommit,
		Timestamps:   client.ManifestTimestamps{Finished: "2026-12-19T00:00:01Z"},
		CreatedAt:    "2026-12-19T00:00:01Z",
		Attempts: []client.ManifestAttempt{
			{Number: 1, JobID: fxJobID, State: "success", Finished: "2026-12-19T00:00:01Z"},
		},
		DatumResults: []client.ManifestDatumResult{
			{
				DatumID:      "datum-1",
				Outcome:      "success",
				InputFiles:   []client.ManifestDatumFile{{Path: "data.txt", Hash: dataSHA, Size: uint64(len(data))}},
				OutputFiles:  []client.ManifestDatumFile{{Path: "out.txt", Hash: outSHA, Size: uint64(len(out))}},
				OutputCommit: fxOutputCommit,
			},
		},
	}
	manifest.ID = manifestContentID(&manifest)

	job := map[string]any{
		"id":                  fxJobID,
		"pipeline":            fxPipeline,
		"state":               "success",
		"inputCommits":        []string{fxInputCommit},
		"inputBindings":       []bindingRec{{Key: "data", Repo: fxInputRepo, Branch: "master", Commit: fxInputCommit}},
		"inputBindingVersion": 1,
		"outputCommit":        fxOutputCommit,
		"version":             1,
		"specCommit":          fxSpecCommit,
		"started":             "2026-12-19T00:00:00Z",
		"finished":            "2026-12-19T00:00:01Z",
		"delivery":            publication.Key(fxPipeline, "master", fxOutputCommit),
		"manifest":            manifest,
		"quality": map[string]any{
			"state": "passed", "passed": true, "quarantined": false, "reportAvailable": true,
		},
		"datumResults": map[string]any{
			"datum-1": datumRec{
				Outcome: "success", OutputCommit: fxOutputCommit,
				InputFiles: []fileRefRec{{Path: "data.txt", Hash: dataSHA, Size: uint64(len(data))}},
				Files:      []fileRefRec{{Path: "out.txt", Hash: outSHA, Size: uint64(len(out))}},
			},
		},
	}
	quality := client.QualityReport{
		SchemaVersion: 1,
		JobID:         fxJobID,
		Pipeline:      fxPipeline,
		OutputCommit:  fxOutputCommit,
		Passed:        true,
		Checks: []client.QualityCheckResult{
			{Name: "schema", Type: "builtin", Builtin: "schema", Status: "passed", Passed: true, Duration: "0s"},
		},
	}
	artifact := client.JobArtifacts{
		SchemaVersion: client.ArtifactSchemaVersion,
		JobID:         fxJobID,
		Pipeline:      fxPipeline,
		OutputCommit:  fxOutputCommit,
		Artifacts: []client.JobArtifact{
			{Path: "out.txt", Size: int64(len(out)), Digest: outSHA, ContentType: "text/plain"},
		},
	}
	promoID := promotion.PromotionID("fixture-promo")
	promo := client.PromotionRecord{
		SchemaVersion:           promotion.SchemaVersion,
		ID:                      promoID,
		Action:                  promotion.ActionPromote,
		Status:                  promotion.StatusNoop,
		IdempotencyKey:          "fixture-promo",
		RequestHash:             shaHex("request"),
		PlanHash:                shaHex("plan"),
		Source:                  client.PromotionRevision{Ref: "data@master", Repo: fxInputRepo, Branch: "master", Commit: fxInputCommit, OriginBranch: "master", Finished: true},
		Destination:             client.PromotionRecordDestination{Ref: "data@master", Repo: fxInputRepo, Branch: "master", PriorHead: fxInputCommit, ResultingHead: fxInputCommit},
		ExpectedDestinationHead: fxInputCommit,
		ResultRevision:          fxInputCommit,
		NoChanges:               true,
		Diff:                    client.PromotionDiff{BaseRevision: fxInputCommit, HeadRevision: fxInputCommit, Files: []client.PromotionDiffFile{}},
		Provenance:              client.PromotionProvenance{SourceCommit: fxInputCommit, RecordedProvenance: []string{}, ProducerJobs: []client.PromotionProducerJob{}, Complete: true, Unavailable: []client.PromotionGap{}},
		Validation:              client.PromotionValidation{Policy: promotion.PolicyRequire, Outcome: promotion.OutcomeSkipped, Revision: fxInputCommit, Checks: []client.PromotionCheck{}},
		Downstream:              []client.PromotionDownstreamEntry{},
		Delivery:                client.PromotionDelivery{Action: "none"},
		Result:                  client.PromotionRecordResult{FromHead: fxInputCommit, ToHead: fxInputCommit},
		CreatedAt:               "2026-12-19T00:00:00Z",
		CompletedAt:             "2026-12-19T00:00:00Z",
	}

	files := map[string]string{
		objectRel(dataSHA): data,
		objectRel(outSHA):  out,
		objectRel(specSHA): "{}",
		"repos/data/commits/" + fxInputCommit + ".json": jsonStr(map[string]any{
			"id": fxInputCommit, "repo": fxInputRepo, "branch": "master", "finished": true,
			"ops": []opRec{{Path: "data.txt", SHA: dataSHA, Size: uint64(len(data))}},
		}),
		"repos/data/refs/master": fxInputCommit + "\n",
		"repos/pipe/commits/" + fxOutputCommit + ".json": jsonStr(map[string]any{
			"id": fxOutputCommit, "repo": fxPipeline, "branch": "master", "finished": true,
			"provenance": []string{fxInputCommit},
			"ops":        []opRec{{Path: "out.txt", SHA: outSHA, Size: uint64(len(out))}},
		}),
		"repos/pipe/refs/master": fxOutputCommit + "\n",
		"repos/spec/commits/" + fxSpecCommit + ".json": jsonStr(map[string]any{
			"id": fxSpecCommit, "repo": "spec", "branch": "master", "finished": true,
			"ops": []opRec{{Path: "spec.json", SHA: specSHA, Size: 2}},
		}),
		"repos/spec/refs/master":                                       fxSpecCommit + "\n",
		"pipelines/pipe.json":                                          jsonStr(pipelineRec),
		"pipelines/versions/pipe/1.json":                               jsonStr(pipelineRec),
		"jobs/" + fxJobID + "/job.json":                                jsonStr(job),
		"jobs/" + fxJobID + "/quality.json":                            jsonStr(quality),
		"artifacts/" + fxJobID + "/manifest.json":                      jsonStr(artifact),
		"artifacts/" + fxJobID + "/blobs/" + outSHA[:2] + "/" + outSHA: out,
		"deliveries/" + publication.Key(fxPipeline, "master", fxOutputCommit) + ".json": jsonStr(map[string]any{
			"key": publication.Key(fxPipeline, "master", fxOutputCommit), "commitId": fxOutputCommit,
			"repo": fxPipeline, "branch": "master", "state": "delivered",
			"subscribers": map[string]any{fxPipeline: map[string]any{"state": "delivered", "jobId": fxJobID}},
		}),
		"promotions/" + promoID + ".json": jsonStr(promo),
		"tags/v1":                         fxInputCommit + "\n",
		"backups/state.json":              jsonStr(map[string]any{"schemaVersion": 1}),
	}
	return files
}

func jsonStr(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func writeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func fixedNow() time.Time { return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC) }

func runFixture(t *testing.T, files map[string]string, mutate func(*Options)) client.DeepCheckReport {
	t.Helper()
	dir := writeFixture(t, files)
	opts := Options{StateDir: dir, Now: fixedNow}
	if mutate != nil {
		mutate(&opts)
	}
	rep, err := Run(opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return rep
}

func TestValidGraphFullAndScoped(t *testing.T) {
	files := validFixture(t)
	rep := runFixture(t, files, nil)
	if rep.Status != "passed" || !rep.Complete || rep.Truncated {
		t.Fatalf("valid graph report = status %s complete %v truncated %v findings=%+v", rep.Status, rep.Complete, rep.Truncated, rep.Findings)
	}
	for _, f := range rep.Findings {
		if f.Severity == SeverityViolation || f.Severity == SeverityWarning {
			t.Errorf("unexpected non-allowed finding: %+v", f)
		}
	}
	repRepo := runFixture(t, files, func(o *Options) { o.Repo = fxInputRepo })
	if repRepo.Status != "passed" || repRepo.Mode != "repo" || repRepo.Scope.Repo != fxInputRepo {
		t.Fatalf("repo scope report = %+v", repRepo)
	}
	repJob := runFixture(t, files, func(o *Options) { o.Job = fxJobID })
	if repJob.Status != "passed" || repJob.Mode != "job" || repJob.Scope.Job != fxJobID {
		t.Fatalf("job scope report = %+v findings=%+v", repJob, repJob.Findings)
	}
	repSpec := runFixture(t, files, func(o *Options) { o.Repo = "spec" })
	if repSpec.Status != "passed" || repSpec.Scope.Repo != "spec" {
		t.Fatalf("spec repo scope = %+v", repSpec)
	}
}
