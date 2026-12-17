package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func TestHealthQualityVisibility(t *testing.T) {
	d := newHealthTestDaemon(t)
	for _, rec := range []*pipelineRec{
		{Pipeline: client.Pipeline{Name: "qfail"}, State: stateRunning, Version: 1,
			LastQuality: &client.JobQuality{State: client.QualityStateQuarantineFailed, Quarantine: &client.QualityQuarantineEvidence{Repository: "q", Branch: "master", Error: "disk full"}}},
		{Pipeline: client.Pipeline{Name: "qquarantine"}, State: stateRunning, Version: 1,
			LastQuality: &client.JobQuality{State: client.QualityStateQuarantined, Quarantined: true, Quarantine: &client.QualityQuarantineEvidence{Repository: "q", Branch: "master", Commit: "c1"}}},
		{Pipeline: client.Pipeline{Name: "qpassed"}, State: stateRunning, Version: 1,
			LastQuality: &client.JobQuality{State: client.QualityStatePassed, Passed: true}},
	} {
		if err := d.savePipeline(rec); err != nil {
			t.Fatalf("save pipeline %s: %v", rec.Pipeline.Name, err)
		}
	}
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Pipelines.QualityFailed != 1 || rep.Pipelines.Quarantined != 1 ||
		len(rep.Pipelines.QualityFailing) != 1 || rep.Pipelines.QualityFailing[0] != "qfail" {
		t.Fatalf("health quality counts = %+v", rep.Pipelines)
	}
	var issue *client.HealthIssue
	for i := range rep.Issues {
		if rep.Issues[i].Code == "quality_failures" {
			issue = &rep.Issues[i]
		}
	}
	if issue == nil || issue.Severity != "warning" ||
		!strings.Contains(issue.Message, "qfail") || !strings.Contains(issue.Message, "quarantined") {
		t.Fatalf("quality issue = %+v issues=%+v", issue, rep.Issues)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"qualityFailed":1`, `"quarantined":1`, `"qualityFailing":["qfail"]`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("health JSON missing %q: %s", want, raw)
		}
	}
}
