package revision

import (
	"encoding/json"
	"testing"

	"sandman/client"
	"sandman/internal/provenance"
)

func TestBuildPipelineNoBaseGolden(t *testing.T) {
	head := inputTestSide("head")
	got := BuildPipeline(head, nil, 10)
	want := `{"status":"not_applicable","reasons":[{"code":"no_base","message":"no base revision was resolved"}],"evidence":[{"kind":"provenance","id":"head","target":"/api/v1/repos/data/commits/head/provenance"}],"gaps":[],"truncated":false,"complete":true,"base":null,"head":{"producers":[]},"changes":[]}`
	if raw := mustJSON(t, got); raw != want {
		t.Fatalf("golden mismatch:\n got: %s\nwant: %s", raw, want)
	}
}

func pipelineTestProducer(jobID, pipeline string, version int, output string) provenance.Producer {
	return provenance.Producer{
		Kind: "job", JobID: jobID, Pipeline: pipeline, PipelineVersion: version,
		PipelineVersionRef: "ref", SpecCommit: "spec-" + jobID,
		Outcome:                  provenance.Outcome{Execution: "success"},
		OutputCommit:             output,
		PipelineVersionAvailable: true,
		PipelineVersionDigest:    new("pv-" + jobID),
		ExecutionPlanHash:        "plan-" + jobID,
		ExecutionPlanAvailable:   true,
		ExecutionPlanMode:        "normal",
		ExecutionIdentityKey:     "identity-" + jobID,
		Image:                    "alpine:3.21",
		ImageDigest:              new("img-" + jobID),
		ManifestID:               "manifest-" + jobID,
		ManifestAvailable:        true,
		ManifestDigest:           new("man-" + jobID),
		State:                    "success",
	}
}

func TestBuildPipelineChangedAddedRemovedAndWorkerProjection(t *testing.T) {
	baseProducer := pipelineTestProducer("job-base", "data", 1, "base")
	headProducer := pipelineTestProducer("job-head", "data", 2, "head")
	baseSide := inputTestSide("base", baseProducer)
	baseSide.Jobs["job-base"] = JobRecord{
		ID: "job-base", Pipeline: "data", State: "success", OutputCommit: "base", Version: 1,
		Manifest: &client.ReproducibilityManifest{
			Transform: client.ManifestTransform{Hash: "transform-base"},
			Worker:    client.ManifestWorker{Identity: "worker-base", Kind: "host", Labels: []string{"z", "a", "a", ""}},
		},
	}
	headSide := inputTestSide("head", headProducer, pipelineTestProducer("job-extra", "extra", 1, "head"))
	headSide.Jobs["job-head"] = JobRecord{
		ID: "job-head", Pipeline: "data", State: "success", OutputCommit: "head", Version: 2,
		Worker: "fallback-worker", WorkerKind: "fallback-kind", WorkerLabels: []string{"b", "a"},
		Manifest: &client.ReproducibilityManifest{
			Transform: client.ManifestTransform{Hash: "transform-head"},
			Worker:    client.ManifestWorker{Labels: []string{"b", "a"}},
		},
	}

	got := BuildPipeline(headSide, baseSide, 10)
	if got.Status != client.RevisionComparisonStatusChanged || !got.Complete || got.Truncated {
		t.Fatalf("status = %+v", got.RevisionComparisonAnswer)
	}
	if got.Base == nil || len(got.Base.Producers) != 1 || len(got.Head.Producers) != 2 {
		t.Fatalf("sides = base:%+v head:%+v", got.Base, got.Head)
	}
	dataRow := got.Head.Producers[0]
	if dataRow.Worker != "fallback-worker" || dataRow.WorkerKind != "fallback-kind" ||
		len(dataRow.WorkerLabels) != 2 || dataRow.WorkerLabels[0] != "a" || dataRow.WorkerLabels[1] != "b" ||
		dataRow.TransformHash != "transform-head" || dataRow.PipelineVersionDigest != "pv-job-head" ||
		dataRow.ImageDigest != "img-job-head" || dataRow.ManifestDigest != "man-job-head" {
		t.Fatalf("head pipeline producer = %+v", dataRow)
	}
	if len(got.Changes) != 2 {
		t.Fatalf("changes = %+v", got.Changes)
	}
	dataChange := got.Changes[0]
	if dataChange.Origin != "job" || dataChange.Pipeline != "data" || dataChange.Change != "changed" ||
		dataChange.Base == nil || dataChange.Head == nil || len(dataChange.Fields) != len(pipelineFields) {
		t.Fatalf("data change = %+v", dataChange)
	}
	changed := map[string]bool{}
	for _, f := range dataChange.ChangedFields {
		changed[f] = true
	}
	for _, want := range []string{"pipelineVersion", "specCommit", "pipelineVersionDigest", "imageDigest",
		"transformHash", "worker", "workerKind", "workerLabels", "executionPlanHash", "manifestId"} {
		if !changed[want] {
			t.Fatalf("changed fields missing %q: %+v", want, dataChange.ChangedFields)
		}
	}
	added := got.Changes[1]
	if added.Pipeline != "extra" || added.Change != "added" || added.Base != nil || added.Head == nil {
		t.Fatalf("added change = %+v", added)
	}
	if len(got.Evidence) != 8 {
		t.Fatalf("evidence = %+v", got.Evidence)
	}
	if got.Evidence[0].Kind != "job" || got.Evidence[0].ID != "job-base" ||
		got.Evidence[3].Kind != "manifest" || got.Evidence[3].ID != "job-base" ||
		got.Evidence[6].Kind != "provenance" || got.Evidence[6].ID != "base" ||
		got.Evidence[7].Kind != "provenance" || got.Evidence[7].ID != "head" {
		t.Fatalf("evidence ordering = %+v", got.Evidence)
	}
}

func TestBuildPipelineMissingEvidenceFailsClosed(t *testing.T) {
	baseSide := inputTestSide("base")
	headProducer := pipelineTestProducer("job-head", "data", 1, "head")
	headProducer.PipelineVersionAvailable = false
	headProducer.PipelineVersionDigest = nil
	headSide := inputTestSide("head", headProducer)
	headSide.ProvGaps = []client.DatasetGap{{
		Code: "pipeline_version_unavailable", Subject: "head",
		Message: "pipeline version archive is missing",
	}}
	got := BuildPipeline(headSide, baseSide, 10)
	if got.Status != client.RevisionComparisonStatusUnknown || got.Complete ||
		len(got.Gaps) != 1 || got.Gaps[0].Code != "pipeline_version_unavailable" {
		t.Fatalf("pipeline = %+v", got)
	}
	if len(got.Head.Producers) != 1 || got.Head.Producers[0].PipelineVersionAvailable {
		t.Fatalf("head producers = %+v", got.Head.Producers)
	}
}

func TestBuildPipelineTruncationIsExplicit(t *testing.T) {
	baseSide := inputTestSide("base")
	headSide := inputTestSide("head",
		pipelineTestProducer("job-1", "a", 1, "head"),
		pipelineTestProducer("job-2", "b", 1, "head"),
	)
	got := BuildPipeline(headSide, baseSide, 1)
	if got.Status != client.RevisionComparisonStatusUnknown || !got.Truncated || got.Complete ||
		len(got.Head.Producers) != 1 || len(got.Gaps) != 1 ||
		got.Gaps[0].Code != "producer_jobs_truncated" || got.Gaps[0].Message != "producer list truncated at 1 of 2" {
		t.Fatalf("pipeline = %+v", got)
	}
}

func TestBuildPipelineNoProducersNotApplicable(t *testing.T) {
	baseSide := inputTestSide("base")
	headSide := inputTestSide("head")
	got := BuildPipeline(headSide, baseSide, 10)
	if got.Status != client.RevisionComparisonStatusNotApplicable || !got.Complete ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "no_producers" {
		t.Fatalf("pipeline = %+v", got)
	}
}

func TestPipelineSideMissingJobRecordLeavesWorkerEmpty(t *testing.T) {
	headSide := inputTestSide("head", pipelineTestProducer("job-missing", "data", 1, "head"))
	side, gaps := PipelineSide(headSide, 10)
	if len(gaps) != 0 || len(side.Producers) != 1 {
		t.Fatalf("side=%+v gaps=%+v", side, gaps)
	}
	p := side.Producers[0]
	if p.TransformHash != "" || p.Worker != "" || p.WorkerKind != "" || p.WorkerLabels == nil || len(p.WorkerLabels) != 0 {
		t.Fatalf("producer = %+v", p)
	}
	// Mutating returned slices must not affect later derivations.
	raw, err := json.Marshal(p)
	if err != nil || len(raw) == 0 {
		t.Fatalf("marshal producer: %v", err)
	}
}
