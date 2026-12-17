package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/project"
)

func TestDoctorQualityVisibility(t *testing.T) {
	rep := healthyTestReport()
	rep.Status = client.HealthStatusDegraded
	rep.Pipelines.QualityFailed = 1
	rep.Pipelines.Quarantined = 2
	rep.Pipelines.QualityFailing = []string{"train"}
	rep.Issues = []client.HealthIssue{{
		Severity: "warning", Code: "quality_failures",
		Message: "1 pipeline(s) with failed quality gates, 2 quarantined: train",
	}}
	h := healthHandler(t, rep)
	out, errOut, code := runDoctorBinary(t, h, nil, "doctor")
	if code != 0 {
		t.Fatalf("doctor exit %d stderr=%q", code, errOut)
	}
	for _, want := range []string{"quality", "1 failed pipeline(s), 2 quarantined", "train", "quality_failures"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output %q missing %q", out, want)
		}
	}
	out, errOut, code = runDoctorBinary(t, h, nil, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor --json exit %d stderr=%q", code, errOut)
	}
	var decoded client.HealthReport
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("doctor --json: %v (%q)", err, out)
	}
	if decoded.Pipelines.QualityFailed != 1 || decoded.Pipelines.Quarantined != 2 ||
		len(decoded.Pipelines.QualityFailing) != 1 || decoded.Pipelines.QualityFailing[0] != "train" {
		t.Fatalf("doctor quality JSON = %+v", decoded.Pipelines)
	}
	out, _, code = runDoctorBinary(t, h, nil, "check")
	if code != 0 {
		t.Fatalf("check exit %d", code)
	}
	if !strings.Contains(out, "quality: 1 failed pipeline(s), 2 quarantined (train)") {
		t.Fatalf("check output missing quality line: %q", out)
	}
}

func TestProjectStatusRenderQualityVisibility(t *testing.T) {
	q := &client.JobQuality{
		State:        client.QualityStateQuarantineFailed,
		Policy:       client.QualityPolicyQuarantine,
		Reason:       "quality gate failed: quarantine write failed: disk full: failed checks: requiredPaths (missing)",
		FailedChecks: []string{"requiredPaths"},
		Quarantine: &client.QualityQuarantineEvidence{
			Enabled: true, Policy: client.QualityPolicyQuarantine, Attempted: true,
			Repository: "quarantine", Branch: "master", PathPrefix: ".quarantine", Error: "disk full",
		},
	}
	rep := &project.StatusReport{
		Project: "ml-demo",
		Status:  project.StatusFailed,
		Pipelines: []project.PipelineStatus{{
			Name: "train", Deployed: true, Change: project.ActionNoop,
			Health: project.PipelineHealth{State: "running", Ready: true, Quality: q},
		}},
		Jobs: project.JobReport{
			Failed: 1,
			RecentFailures: []project.FailedJobStatus{{
				ID: "job-q", Pipeline: "train", State: "failure", Outcome: "failed",
				Reason: q.Reason, Quality: q, Hint: "sandman explain job job-q",
			}},
		},
	}
	var buf bytes.Buffer
	renderProjectStatus(&buf, rep)
	out := buf.String()
	for _, want := range []string{
		"quality: state=quarantine_failed policy=quarantine",
		"reason=quality gate failed: quarantine write failed: disk full",
		"quality=quarantine_failed",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("human status output missing %q:\n%s", want, out)
		}
	}
}

func TestProjectStatusCLIEndToEndQuality(t *testing.T) {
	srv := newStatusHTTPServer()
	startStatusServer(t, srv)
	srv.health = client.HealthReport{SchemaVersion: client.HealthSchemaVersion, Status: client.HealthStatusHealthy}
	path := writeCLIProject(t, cliProjectYAML("python train.py"))
	seedStatusDeployed(t, srv, path)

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
	pi := srv.pipelines["train"]
	pi.LastQuality = q
	srv.pipelines["train"] = pi
	srv.jobs = []client.Job{{
		ID: "job-q", Pipeline: "train", State: "failure", Reason: q.Reason,
		Started: "2026-12-17T00:00:00Z", Finished: "2026-12-17T00:00:01Z", Quality: q,
	}}

	out, errOut, err := runCLIProjectCmd(t, newProjectStatusCmd(), path, "--json")
	if err != nil {
		t.Fatalf("status --json: %v (stderr=%s)", err, errOut)
	}
	decoded := decodeStatusJSON(t, out)
	if len(decoded.Pipelines) != 1 || decoded.Pipelines[0].Health.Quality == nil ||
		decoded.Pipelines[0].Health.Quality.State != client.QualityStateQuarantined {
		t.Fatalf("status JSON pipeline quality = %+v", decoded.Pipelines)
	}
	if len(decoded.Jobs.RecentFailures) != 1 || decoded.Jobs.RecentFailures[0].Quality == nil ||
		decoded.Jobs.RecentFailures[0].Quality.Quarantine == nil ||
		decoded.Jobs.RecentFailures[0].Quality.Quarantine.Commit != "qc1" {
		t.Fatalf("status JSON failure quality = %+v", decoded.Jobs.RecentFailures)
	}
	out, errOut, err = runCLIProjectCmd(t, newProjectStatusCmd(), path)
	if err != nil {
		t.Fatalf("status human: %v (stderr=%s)", err, errOut)
	}
	for _, want := range []string{"quality: state=quarantined", "quarantine=quarantine@master:.quarantine#qc1", "quality=quarantined"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status human output missing %q:\n%s", want, out)
		}
	}
}
