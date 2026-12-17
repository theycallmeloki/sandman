package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"sandman/client"
	"sandman/internal/quality"
)

func TestJobQualityEvidencePersistsForDeclaredQuality(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{state: dir}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:    "quality-pipe",
			Quality: json.RawMessage(`{"minFiles":1,"requiredPaths":["result.txt"]}`),
		},
		Version: 1,
	}
	rec := &jobRec{
		ID:          "quality-job",
		Pipeline:    "quality-pipe",
		State:       stateRunning,
		DatumIDs:    []string{"d1"},
		DatumStates: map[string]string{"d1": "success"},
	}
	report, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(pl, rec, outDir)
	if err != nil {
		t.Fatalf("evaluate quality: %v", err)
	}
	if !report.Passed {
		t.Fatalf("quality report failed: %+v", report)
	}
	loaded, err := quality.LoadReport(d.jobDir(rec.ID))
	if err != nil {
		t.Fatalf("load durable quality report: %v", err)
	}
	if loaded.JobID != rec.ID || loaded.Pipeline != pl.Pipeline.Name || !loaded.Passed {
		t.Fatalf("durable quality report = %+v", loaded)
	}
}

func TestDecodePipelineQualityEmptyAndMalformed(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("null"), json.RawMessage("  null  ")} {
		q, err := decodePipelineQuality(raw)
		if err != nil || q != nil {
			t.Fatalf("decodePipelineQuality(%q) = %+v, %v; want nil, nil", string(raw), q, err)
		}
	}
	if _, err := decodePipelineQuality(json.RawMessage(`{"minFiles":"bad"}`)); err == nil {
		t.Fatal("decodePipelineQuality accepted malformed quality block")
	}
}
