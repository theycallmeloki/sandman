package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/publication"
)

func deepDrillSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func deepDrillJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// deepDrillManifest builds a reproducibility manifest whose deterministic ID
// matches the verifier's content identity (excluding the ID field).
func deepDrillManifest(jobID string, dataSHA, outSHA string) client.ReproducibilityManifest {
	m := client.ReproducibilityManifest{
		SchemaVersion:       client.ManifestSchemaVersion,
		JobID:               jobID,
		Pipeline:            "pipe",
		PipelineVersion:     1,
		PipelineVersionRef:  "3333333333333333",
		State:               "success",
		InputBindingVersion: 1,
		Inputs:              []client.ManifestInput{{Key: "data", Repo: "data", Branch: "master", Commit: "1111111111111111"}},
		InputCommits:        []string{"1111111111111111"},
		OutputCommit:        "2222222222222222",
		Timestamps:          client.ManifestTimestamps{Finished: "2026-12-19T00:00:01Z"},
		CreatedAt:           "2026-12-19T00:00:01Z",
		Attempts:            []client.ManifestAttempt{{Number: 1, JobID: jobID, State: "success"}},
		DatumResults: []client.ManifestDatumResult{{
			DatumID:      "datum-1",
			Outcome:      "success",
			InputFiles:   []client.ManifestDatumFile{{Path: "data.txt", Hash: dataSHA, Size: 5}},
			OutputFiles:  []client.ManifestDatumFile{{Path: "out.txt", Hash: outSHA, Size: 5}},
			OutputCommit: "2222222222222222",
		}},
	}
	b, _ := json.Marshal(m)
	sum := sha256.Sum256(b)
	m.ID = hex.EncodeToString(sum[:])
	return m
}

func deepDrillFiles(t *testing.T) map[string]string {
	t.Helper()
	data, out := "hello", "world"
	dataSHA, outSHA, specSHA := deepDrillSHA(data), deepDrillSHA(out), deepDrillSHA("{}")
	pipeline := client.Pipeline{
		Name: "pipe", OutputBranch: "master",
		Input:     &client.Input{Repo: "data", Glob: "*"},
		Transform: &client.Transform{Cmd: []string{"true"}},
	}
	pipelineRec := map[string]any{"pipeline": pipeline, "state": "running", "version": 1, "specCommit": "3333333333333333"}
	manifest := deepDrillManifest("job-1", dataSHA, outSHA)
	job := map[string]any{
		"id": "job-1", "pipeline": "pipe", "state": "success",
		"inputCommits":        []string{"1111111111111111"},
		"inputBindings":       []map[string]any{{"key": "data", "repo": "data", "branch": "master", "commit": "1111111111111111"}},
		"inputBindingVersion": 1, "outputCommit": "2222222222222222", "version": 1,
		"specCommit": "3333333333333333", "started": "2026-12-19T00:00:00Z", "finished": "2026-12-19T00:00:01Z",
		"delivery": publication.Key("pipe", "master", "2222222222222222"),
		"manifest": manifest,
		"quality":  map[string]any{"state": "passed", "passed": true, "quarantined": false, "reportAvailable": true},
	}
	quality := client.QualityReport{
		SchemaVersion: 1, JobID: "job-1", Pipeline: "pipe", OutputCommit: "2222222222222222", Passed: true,
		Checks: []client.QualityCheckResult{{Name: "schema", Type: "builtin", Builtin: "schema", Status: "passed", Passed: true, Duration: "0s"}},
	}
	artifact := client.JobArtifacts{
		SchemaVersion: 1, JobID: "job-1", Pipeline: "pipe", OutputCommit: "2222222222222222",
		Artifacts: []client.JobArtifact{{Path: "out.txt", Size: int64(len(out)), Digest: outSHA}},
	}
	promoID := promotion.PromotionID("drill-promo")
	promo := client.PromotionRecord{
		SchemaVersion: 1, ID: promoID, Action: promotion.ActionPromote, Status: promotion.StatusNoop,
		IdempotencyKey: "drill-promo", RequestHash: deepDrillSHA("req"), PlanHash: deepDrillSHA("plan"),
		Source:                  client.PromotionRevision{Ref: "data@master", Repo: "data", Branch: "master", Commit: "1111111111111111", OriginBranch: "master", Finished: true},
		Destination:             client.PromotionRecordDestination{Ref: "data@master", Repo: "data", Branch: "master", PriorHead: "1111111111111111", ResultingHead: "1111111111111111"},
		ExpectedDestinationHead: "1111111111111111", ResultRevision: "1111111111111111", NoChanges: true,
		Diff:       client.PromotionDiff{BaseRevision: "1111111111111111", HeadRevision: "1111111111111111", Files: []client.PromotionDiffFile{}},
		Provenance: client.PromotionProvenance{SourceCommit: "1111111111111111", RecordedProvenance: []string{}, ProducerJobs: []client.PromotionProducerJob{}, Complete: true, Unavailable: []client.PromotionGap{}},
		Validation: client.PromotionValidation{Policy: promotion.PolicyRequire, Outcome: promotion.OutcomeSkipped, Revision: "1111111111111111", Checks: []client.PromotionCheck{}},
		Downstream: []client.PromotionDownstreamEntry{},
		Delivery:   client.PromotionDelivery{Action: "none"},
		Result:     client.PromotionRecordResult{FromHead: "1111111111111111", ToHead: "1111111111111111"},
		CreatedAt:  "2026-12-19T00:00:00Z", CompletedAt: "2026-12-19T00:00:00Z",
	}
	return map[string]string{
		"repos/.objects/" + dataSHA[:2] + "/" + dataSHA[2:]: data,
		"repos/.objects/" + outSHA[:2] + "/" + outSHA[2:]:   out,
		"repos/.objects/" + specSHA[:2] + "/" + specSHA[2:]: "{}",
		"repos/data/commits/1111111111111111.json": deepDrillJSON(map[string]any{
			"id": "1111111111111111", "repo": "data", "branch": "master", "finished": true,
			"ops": []map[string]any{{"path": "data.txt", "sha": dataSHA, "size": 5}},
		}),
		"repos/data/refs/master": "1111111111111111\n",
		"repos/pipe/commits/2222222222222222.json": deepDrillJSON(map[string]any{
			"id": "2222222222222222", "repo": "pipe", "branch": "master", "finished": true,
			"provenance": []string{"1111111111111111"},
			"ops":        []map[string]any{{"path": "out.txt", "sha": outSHA, "size": 5}},
		}),
		"repos/pipe/refs/master": "2222222222222222\n",
		"repos/spec/commits/3333333333333333.json": deepDrillJSON(map[string]any{
			"id": "3333333333333333", "repo": "spec", "branch": "master", "finished": true,
			"ops": []map[string]any{{"path": "spec.json", "sha": specSHA, "size": 2}},
		}),
		"repos/spec/refs/master":                             "3333333333333333\n",
		"pipelines/pipe.json":                                deepDrillJSON(pipelineRec),
		"pipelines/versions/pipe/1.json":                     deepDrillJSON(pipelineRec),
		"jobs/job-1/job.json":                                deepDrillJSON(job),
		"jobs/job-1/quality.json":                            deepDrillJSON(quality),
		"artifacts/job-1/manifest.json":                      deepDrillJSON(artifact),
		"artifacts/job-1/blobs/" + outSHA[:2] + "/" + outSHA: out,
		"deliveries/" + publication.Key("pipe", "master", "2222222222222222") + ".json": deepDrillJSON(map[string]any{
			"key": publication.Key("pipe", "master", "2222222222222222"), "commitId": "2222222222222222",
			"repo": "pipe", "branch": "master", "state": "delivered",
			"subscribers": map[string]any{"pipe": map[string]any{"state": "delivered", "jobId": "job-1"}},
		}),
		"promotions/" + promoID + ".json": deepDrillJSON(promo),
		"tags/v1":                         "1111111111111111\n",
		"backups/state.json":              deepDrillJSON(map[string]any{"schemaVersion": 1}),
	}
}

func TestRunDrillDeepValid(t *testing.T) {
	archive := writeDrillArchive(t, deepDrillFiles(t), nil)
	res, err := RunDrill(DrillOptions{ArchivePath: archive, Deep: true})
	if err != nil {
		t.Fatalf("deep drill valid: %v (result=%+v)", err, res)
	}
	if res.Status != "success" || !res.DeepRequested || res.DeepCheck == nil {
		t.Fatalf("result = %+v", res)
	}
	if res.DeepCheck.Status != "passed" || !res.DeepCheck.Complete || res.DeepCheck.Truncated {
		t.Fatalf("deep report = %+v", res.DeepCheck)
	}
	if res.Kept {
		t.Fatalf("default temp target should be removed")
	}
	// existing behavior without --deep unchanged
	plain, err := RunDrill(DrillOptions{ArchivePath: archive})
	if err != nil || plain.DeepRequested || plain.DeepCheck != nil {
		t.Fatalf("plain drill = %+v err=%v", plain, err)
	}
}

func TestRunDrillDeepViolationAndSkipRecordCheck(t *testing.T) {
	files := deepDrillFiles(t)
	// mutate a field the existing archive verifier does not inspect
	var q map[string]any
	if err := json.Unmarshal([]byte(files["jobs/job-1/quality.json"]), &q); err != nil {
		t.Fatal(err)
	}
	q["pipeline"] = "wrong-pipeline"
	files["jobs/job-1/quality.json"] = deepDrillJSON(q)
	archive := writeDrillArchive(t, files, nil)

	// without --deep the legacy drill still succeeds
	if res, err := RunDrill(DrillOptions{ArchivePath: archive}); err != nil {
		t.Fatalf("plain drill should not run deep checks: %v", err)
	} else if res.DeepRequested {
		t.Fatalf("plain drill requested deep: %+v", res)
	}

	res, err := RunDrill(DrillOptions{ArchivePath: archive, Deep: true})
	if err == nil {
		t.Fatalf("deep drill should fail: %+v", res)
	}
	if res.Status != "failed" || res.ErrorCode != "consistency_failed" || !strings.Contains(res.Error, "violation") {
		t.Fatalf("deep failure result = %+v", res)
	}
	if res.DeepCheck == nil || res.DeepCheck.Status != "failed" {
		t.Fatalf("embedded deep report = %+v", res.DeepCheck)
	}
	found := false
	for _, f := range res.DeepCheck.Findings {
		if f.Code == "quality.attachment" && f.Severity == "violation" {
			found = true
		}
	}
	if !found {
		t.Fatalf("findings = %+v", res.DeepCheck.Findings)
	}
	if res.Target != "" {
		if _, statErr := os.Stat(res.Target); !os.IsNotExist(statErr) {
			t.Fatalf("deep failure left temp target behind")
		}
	}

	// Explicit target is cleaned on deep failure; --skip-record-check never skips deep.
	explicit := filepath.Join(t.TempDir(), "restore")
	skipRes, skipErr := RunDrill(DrillOptions{ArchivePath: archive, TargetDir: explicit, Deep: true, SkipRecordCheck: true})
	if skipErr == nil || skipRes.ErrorCode != "consistency_failed" {
		t.Fatalf("skip-record-check deep result = %+v err=%v", skipRes, skipErr)
	}
	if _, statErr := os.Stat(explicit); !os.IsNotExist(statErr) {
		t.Fatalf("explicit target was not cleaned on deep failure")
	}
}
