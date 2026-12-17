package project

import (
	"encoding/json"
	"strings"
	"testing"

	"sandman/client"
)

func TestStatusLiveExposesPipelineAndJobQuality(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	sf := newStatusFake()
	deployStatusProject(t, p, sf.fakeLive)
	sf.health = client.HealthReport{SchemaVersion: client.HealthSchemaVersion, Status: client.HealthStatusHealthy}

	q := &client.JobQuality{
		State:           client.QualityStateQuarantined,
		Passed:          false,
		Quarantined:     true,
		Policy:          client.QualityPolicyQuarantine,
		Reason:          "quality gate failed: output quarantined at quarantine@master:.quarantine (commit qc1): failed checks: minFiles (too few files)",
		FailedChecks:    []string{"minFiles"},
		Quarantine:      &client.QualityQuarantineEvidence{Enabled: true, Policy: client.QualityPolicyQuarantine, Attempted: true, Repository: "quarantine", Branch: "master", PathPrefix: ".quarantine", Commit: "qc1"},
		ReportAvailable: true,
	}
	fp := sf.pipelines["train"]
	fp.Info.LastQuality = q
	sf.pipelines["train"] = fp
	sf.jobs = []client.Job{{
		ID: "job-q", Pipeline: "train", State: "failure",
		Reason:  "quality gate failed: output quarantined at quarantine@master:.quarantine (commit qc1)",
		Started: "2026-12-17T00:00:00Z", Finished: "2026-12-17T00:00:01Z", Quality: q,
	}}

	rep, err := StatusLive(sf, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("StatusLive: %v", err)
	}
	if len(rep.Pipelines) != 1 {
		t.Fatalf("pipelines = %+v", rep.Pipelines)
	}
	ps := rep.Pipelines[0]
	if ps.Health.Quality == nil || ps.Health.Quality.State != client.QualityStateQuarantined ||
		ps.Health.Quality.Quarantine == nil || ps.Health.Quality.Quarantine.Commit != "qc1" {
		t.Fatalf("pipeline health quality = %+v", ps.Health.Quality)
	}
	if len(rep.Jobs.RecentFailures) != 1 {
		t.Fatalf("recent failures = %+v", rep.Jobs.RecentFailures)
	}
	fj := rep.Jobs.RecentFailures[0]
	if fj.Quality == nil || fj.Quality.State != client.QualityStateQuarantined ||
		fj.Quality.Quarantine == nil || fj.Quality.Quarantine.Commit != "qc1" {
		t.Fatalf("failed job quality = %+v", fj.Quality)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"quality":`, `"state":"quarantined"`, `"commit":"qc1"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("status JSON missing %q: %s", want, raw)
		}
	}
}
