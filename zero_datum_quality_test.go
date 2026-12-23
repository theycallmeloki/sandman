package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/quality"
)

func zeroDatumTestPipeline(name, repo, glob, qualityJSON string) client.Pipeline {
	return client.Pipeline{
		Name: name,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", "true"},
		},
		Input:   &client.Input{Name: repo, Repo: repo, Branch: "master", Glob: glob},
		Quality: json.RawMessage(qualityJSON),
	}
}

func assertZeroDatumOutcome(t *testing.T, d *daemon, jobID string, want quality.ZeroDatumCategory) quality.ZeroDatumOutcome {
	t.Helper()
	outcome, err := quality.LoadZeroDatumOutcome(d.jobDir(jobID))
	if err != nil {
		t.Fatalf("load zero-datum outcome: %v", err)
	}
	if outcome.Category != want {
		t.Fatalf("zero-datum outcome category = %q, want %q (outcome %+v)", outcome.Category, want, outcome)
	}
	if outcome.JobID != jobID {
		t.Fatalf("zero-datum outcome jobId = %q, want %q", outcome.JobID, jobID)
	}
	return outcome
}

// TestZeroDatumQualityFixtures covers the four zero-datum outcomes:
// legitimate empty without quality requirements, a declared minDatums/minFiles
// violation, a configured-empty allowance that passes, and an unresolved
// multi-input pairing side. It asserts quality execution/evidence, job state,
// and the durable outcome sidecar for every case.
func TestZeroDatumQualityFixtures(t *testing.T) {
	t.Run("empty glob with no quality keeps existing success with no output", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := zeroDatumTestPipeline("zd-legit", "src", "/*.csv", "")
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		if job.State != stateSuccess || job.OutputCommit != "" {
			t.Fatalf("zero-datum no-quality job = %s output=%q (%s), want success with no output", job.State, job.OutputCommit, job.Reason)
		}
		if job.Quality != nil {
			t.Fatalf("zero-datum no-quality job unexpectedly has quality summary: %+v", job.Quality)
		}
		if _, err := os.Stat(filepath.Join(d.jobDir(job.ID), quality.ReportFileName)); !os.IsNotExist(err) {
			t.Fatalf("zero-datum no-quality job wrote quality report: %v", err)
		}
		outcome := assertZeroDatumOutcome(t, d, job.ID, quality.ZeroDatumCategoryLegitimateEmpty)
		if outcome.QualityDeclared || outcome.QualityPassed != nil || len(outcome.UnresolvedSides) != 0 {
			t.Fatalf("legitimate-empty outcome = %+v", outcome)
		}
		if got := st.HeadCommit(p.Name, "master"); got != "" {
			t.Fatalf("zero-datum job advanced output branch to %q", got)
		}
	})

	t.Run("empty glob violates minDatums 3 and minFiles 4 before success settlement", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := zeroDatumTestPipeline("zd-violate", "src", "/*.csv", `{"minDatums":3,"minFiles":4}`)
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		if job.State != stateFailure {
			t.Fatalf("zero-datum quality failure job = %s (%s), want failure", job.State, job.Reason)
		}
		if job.OutputCommit != "" {
			t.Fatalf("zero-datum quality failure opened output commit %q", job.OutputCommit)
		}
		if !strings.Contains(job.Reason, "quality gate failed") ||
			!strings.Contains(job.Reason, "minDatums") ||
			!strings.Contains(job.Reason, "minFiles") ||
			!strings.Contains(job.Reason, "zero-datum outcome: violating") {
			t.Fatalf("zero-datum quality failure reason = %q", job.Reason)
		}
		if job.Quality == nil || job.Quality.Passed || !job.Quality.ReportAvailable {
			t.Fatalf("zero-datum quality summary = %+v", job.Quality)
		}
		if job.Quality.State != client.QualityStateQuarantined || !job.Quality.Quarantined ||
			job.Quality.Quarantine == nil || job.Quality.Quarantine.Commit == "" {
			t.Fatalf("zero-datum quarantined quality evidence = %+v", job.Quality)
		}
		if !hasString(job.Quality.FailedChecks, "minDatums") || !hasString(job.Quality.FailedChecks, "minFiles") {
			t.Fatalf("zero-datum failed checks = %v", job.Quality.FailedChecks)
		}
		rep, err := quality.LoadReport(d.jobDir(job.ID))
		if err != nil {
			t.Fatalf("load zero-datum quality report: %v", err)
		}
		if rep.Passed || !rep.Quarantined || len(rep.Checks) != 2 {
			t.Fatalf("zero-datum quality report = %+v", rep)
		}
		byName := map[string]quality.CheckResult{}
		for _, c := range rep.Checks {
			byName[c.Name] = c
		}
		if c := byName["minDatums"]; c.Passed || c.Limit["minDatums"] != float64(3) || c.Observed["datums"] != float64(0) {
			t.Fatalf("minDatums check = %+v", c)
		}
		if c := byName["minFiles"]; c.Passed || c.Limit["minFiles"] != float64(4) || c.Observed["files"] != float64(0) {
			t.Fatalf("minFiles check = %+v", c)
		}
		outcome := assertZeroDatumOutcome(t, d, job.ID, quality.ZeroDatumCategoryViolating)
		if !outcome.QualityDeclared || outcome.QualityPassed == nil || *outcome.QualityPassed {
			t.Fatalf("violating outcome = %+v", outcome)
		}
		if got := st.HeadCommit(p.Name, "master"); got != "" {
			t.Fatalf("zero-datum quality failure advanced output branch to %q", got)
		}
		q := job.Quality.Quarantine
		if got := st.HeadCommit(q.Repository, q.Branch); got != q.Commit {
			t.Fatalf("zero-datum quarantine head = %q, want %q", got, q.Commit)
		}
		plRec, err := d.loadPipeline(p.Name)
		if err != nil {
			t.Fatal(err)
		}
		if plRec.LastQuality == nil || plRec.LastQuality.State != client.QualityStateQuarantined ||
			plRec.LastQuality.Passed || !strings.Contains(plRec.LastQuality.Reason, "zero-datum outcome: violating") {
			t.Fatalf("pipeline lastQuality after zero-datum violation = %+v", plRec.LastQuality)
		}
	})

	t.Run("empty glob accepted when quality configuration allows empty", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
		p := zeroDatumTestPipeline("zd-config-empty", "src", "/*.csv", `{"maxFailureRatio":0.25}`)
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		if job.State != stateSuccess || job.OutputCommit != "" {
			t.Fatalf("configured-empty job = %s output=%q (%s), want success with no output", job.State, job.OutputCommit, job.Reason)
		}
		if job.Quality == nil || job.Quality.State != client.QualityStatePassed ||
			!job.Quality.Passed || !job.Quality.ReportAvailable {
			t.Fatalf("configured-empty quality summary = %+v", job.Quality)
		}
		if !strings.Contains(job.Quality.Reason, "configured_empty") {
			t.Fatalf("configured-empty quality reason = %q", job.Quality.Reason)
		}
		if job.Quality.Quarantined || job.Quality.Quarantine == nil || job.Quality.Quarantine.Attempted {
			t.Fatalf("configured-empty quarantine evidence = %+v", job.Quality.Quarantine)
		}
		rep, err := quality.LoadReport(d.jobDir(job.ID))
		if err != nil {
			t.Fatalf("load configured-empty quality report: %v", err)
		}
		if !rep.Passed || len(rep.Checks) != 1 || rep.Checks[0].Name != "maxFailureRatio" ||
			!rep.Checks[0].Passed || rep.Checks[0].Observed["datums"] != float64(0) ||
			rep.Checks[0].Observed["failedDatums"] != float64(0) {
			t.Fatalf("configured-empty quality report = %+v", rep)
		}
		outcome := assertZeroDatumOutcome(t, d, job.ID, quality.ZeroDatumCategoryConfiguredEmpty)
		if !outcome.QualityDeclared || outcome.QualityPassed == nil || !*outcome.QualityPassed {
			t.Fatalf("configured-empty outcome = %+v", outcome)
		}
		if got := st.HeadCommit(p.Name, "master"); got != "" {
			t.Fatalf("zero-datum job advanced output branch to %q", got)
		}
		plRec, err := d.loadPipeline(p.Name)
		if err != nil {
			t.Fatal(err)
		}
		if plRec.LastQuality == nil || plRec.LastQuality.State != client.QualityStatePassed ||
			!plRec.LastQuality.Passed || !strings.Contains(plRec.LastQuality.Reason, "configured_empty") {
			t.Fatalf("pipeline lastQuality after configured-empty zero-datum = %+v", plRec.LastQuality)
		}
	})

	t.Run("unresolved multi-input pairing side is classified separately", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		for _, repo := range []string{"a", "b"} {
			if err := st.CreateRepo(repo); err != nil {
				t.Fatal(err)
			}
		}
		c1 := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A"})
		p := client.Pipeline{
			Name: "zd-unresolved",
			Transform: &client.Transform{
				Image: "alpine:3.21",
				Cmd:   []string{"sh", "-c", "true"},
			},
			Input: &client.Input{Cross: []client.Input{
				{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
				{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
			}},
		}
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		if job.State != stateSuccess || job.OutputCommit != "" {
			t.Fatalf("unresolved-pairing no-quality job = %s output=%q (%s), want success with no output", job.State, job.OutputCommit, job.Reason)
		}
		if job.Quality != nil {
			t.Fatalf("unresolved-pairing no-quality job has quality summary: %+v", job.Quality)
		}
		outcome := assertZeroDatumOutcome(t, d, job.ID, quality.ZeroDatumCategoryUnresolvedPairing)
		if len(outcome.UnresolvedSides) != 1 || outcome.UnresolvedSides[0] != "b" {
			t.Fatalf("unresolved sides = %v, want [b]", outcome.UnresolvedSides)
		}
		if outcome.QualityDeclared || outcome.QualityPassed != nil {
			t.Fatalf("unresolved no-quality outcome = %+v", outcome)
		}
		if got := st.HeadCommit(p.Name, "master"); got != "" {
			t.Fatalf("unresolved-pairing job advanced output branch to %q", got)
		}
	})

	t.Run("unresolved pairing with minDatums reports violation and unresolved side", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		for _, repo := range []string{"a", "b"} {
			if err := st.CreateRepo(repo); err != nil {
				t.Fatal(err)
			}
		}
		c1 := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A"})
		p := client.Pipeline{
			Name: "zd-unresolved-q",
			Transform: &client.Transform{
				Image: "alpine:3.21",
				Cmd:   []string{"sh", "-c", "true"},
			},
			Input: &client.Input{Cross: []client.Input{
				{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
				{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
			}},
			Quality: json.RawMessage(`{"minDatums":1,"quarantine":{"enabled":false}}`),
		}
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		if job.State != stateFailure {
			t.Fatalf("unresolved quality job state = %q (%s), want failure", job.State, job.Reason)
		}
		if job.Quality == nil || job.Quality.Passed || !job.Quality.ReportAvailable ||
			job.Quality.State != client.QualityStateFailed || job.Quality.Quarantined {
			t.Fatalf("unresolved quality summary = %+v", job.Quality)
		}
		outcome := assertZeroDatumOutcome(t, d, job.ID, quality.ZeroDatumCategoryViolating)
		if len(outcome.UnresolvedSides) != 1 || outcome.UnresolvedSides[0] != "b" {
			t.Fatalf("violating unresolved sides = %v, want [b]", outcome.UnresolvedSides)
		}
		if outcome.QualityPassed == nil || *outcome.QualityPassed {
			t.Fatalf("violating outcome = %+v", outcome)
		}
		if got := st.HeadCommit(p.Name, "master"); got != "" {
			t.Fatalf("unresolved quality failure advanced output branch to %q", got)
		}
	})
}

func hasString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
