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

func partialQualityPipeline(name, qualityJSON string) client.Pipeline {
	return client.Pipeline{
		Name: name,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd: []string{"sh", "-c",
				`if [ -f "$src/bad.txt" ]; then echo "bad datum"; exit 1; fi; cat "$src/good.txt" > "$OUT/result.txt"`},
		},
		Input:   &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*.txt"},
		Quality: json.RawMessage(qualityJSON),
	}
}

// TestFourthAuditC5PartialFailureQualityEvaluationBeforePublication locks the C5
// cross-feature fixture: two datums, one succeeds and one fails. A declared
// quality contract must be evaluated against the merged partial output and the
// real failed-datum ratio before publication. A rejected gate quarantines the
// partial output and suppresses the production output branch; a gate allowing
// the failure ratio records passing evidence and publishes the partial output
// with the job still failed.
func TestFourthAuditC5PartialFailureQualityEvaluationBeforePublication(t *testing.T) {
	t.Run("maxFailureRatio rejection quarantines partial output and suppresses production", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		const qbranch = "q-partial"
		c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
		p := partialQualityPipeline("partial-reject", `{
			"maxFailureRatio": 0,
			"quarantine": {"repository": "quarantine", "branch": "q-partial", "pathPrefix": ".quarantine"}
		}`)
		rpSavePipeline(t, d, p, 1)
		ibSavePipeline(t, d, client.Pipeline{
			Name: "partial-downstream",
			Transform: &client.Transform{
				Image: "alpine:3.21",
				Cmd:   []string{"sh", "-c", "true"},
			},
			Input: &client.Input{Name: "partial-reject", Repo: "partial-reject", Branch: "master", Glob: "/*"},
		})

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateFailure {
			t.Fatalf("partial quality-rejected job state = %q (%s), want failure", job.State, job.Reason)
		}
		if !strings.Contains(job.Reason, "quality gate failed") ||
			!strings.Contains(job.Reason, "maxFailureRatio") ||
			!strings.Contains(job.Reason, "execution:") ||
			!strings.Contains(job.Reason, "bad.txt") {
			t.Fatalf("partial quality-rejected reason = %q", job.Reason)
		}
		if job.Quality == nil || job.Quality.Passed || !job.Quality.ReportAvailable ||
			job.Quality.State != client.QualityStateQuarantined || !job.Quality.Quarantined ||
			job.Quality.Quarantine == nil || job.Quality.Quarantine.Commit == "" {
			t.Fatalf("partial quality summary = %+v", job.Quality)
		}
		if !hasString(job.Quality.FailedChecks, "maxFailureRatio") {
			t.Fatalf("partial failed checks = %v, want maxFailureRatio", job.Quality.FailedChecks)
		}
		q := job.Quality.Quarantine
		if q.Repository != "quarantine" || q.Branch != qbranch || q.PathPrefix != ".quarantine" {
			t.Fatalf("partial quarantine destination = %+v", q)
		}
		// Durable report carries the real failed-datum ratio (1 of 2) and the
		// opened output commit, and records the quarantined partial output.
		rep, err := quality.LoadReport(d.jobDir(job.ID))
		if err != nil {
			t.Fatalf("load partial quality report: %v", err)
		}
		if rep.Passed || !rep.Quarantined || rep.OutputCommit != job.OutputCommit ||
			len(rep.Checks) != 1 || rep.Checks[0].Name != "maxFailureRatio" {
			t.Fatalf("partial quality report = %+v", rep)
		}
		check := rep.Checks[0]
		if check.Passed || check.Observed["datums"] != float64(2) || check.Observed["failedDatums"] != float64(1) ||
			check.Observed["failureRatio"] != 0.5 {
			t.Fatalf("maxFailureRatio check evidence = %+v", check)
		}
		// Branch heads: production never advanced to the partial output, the
		// opened managed output commit was abandoned (terminal, not open, not
		// on the branch), and the successful datum's partial output landed
		// only in quarantine under the configured prefix.
		if got := st.HeadCommit(p.Name, "master"); got != "" {
			t.Fatalf("production output branch advanced to %q on rejected partial output", got)
		}
		open, err := st.LoadCommitByID(job.OutputCommit)
		if err != nil {
			t.Fatalf("load opened output commit %q: %v", job.OutputCommit, err)
		}
		if !open.Finished || open.Lifecycle != client.CommitLifecycleAbandoned ||
			open.ManagedJobID != job.ID || open.LifecycleReason == "" || open.LifecycleAt == "" {
			t.Fatalf("rejected partial output commit lifecycle = %+v", open)
		}
		if job.Outcome == nil || job.Outcome.Publication != client.PublicationOutcomeQuarantined ||
			job.Outcome.DataQuality != client.DataQualityOutcomeRejected ||
			job.Outcome.Execution != client.ExecutionOutcomePartialFailure ||
			job.Outcome.Quarantine == nil || job.Outcome.Quarantine.Commit != q.Commit ||
			job.Outcome.OutputCommitLifecycle != client.CommitLifecycleAbandoned {
			t.Fatalf("rejected partial outcome = %+v", job.Outcome)
		}
		if got := st.HeadCommit("quarantine", qbranch); got != q.Commit {
			t.Fatalf("quarantine branch head = %q, want %q", got, q.Commit)
		}
		if got, err := st.GetFile(q.Commit, ".quarantine/result.txt"); err != nil || string(got) != "good" {
			t.Fatalf("quarantined partial output = %q, %v", got, err)
		}
		if _, err := st.GetFile(q.Commit, "result.txt"); err == nil {
			t.Fatal("quarantined partial output leaked an unprefixed path")
		}
		if n := qualityJobCount(d, "partial-downstream"); n != 0 {
			t.Fatalf("partial quality rejection triggered %d downstream job(s)", n)
		}
	})

	t.Run("default conservative policy retains passing partial output without advancing production", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
		p := partialQualityPipeline("partial-allow", `{"maxFailureRatio":0.5}`)
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateFailure {
			t.Fatalf("partial allowed job state = %q (%s), want execution failure", job.State, job.Reason)
		}
		if strings.Contains(job.Reason, "quality gate failed") {
			t.Fatalf("partial allowed job reason mentions quality gate failure: %q", job.Reason)
		}
		if !strings.Contains(job.Reason, "bad.txt") {
			t.Fatalf("partial allowed job reason = %q, want failed datum evidence", job.Reason)
		}
		if job.Quality == nil || !job.Quality.Passed || !job.Quality.ReportAvailable ||
			job.Quality.State != client.QualityStatePassed || job.Quality.Quarantined {
			t.Fatalf("partial allowed quality summary = %+v", job.Quality)
		}
		if job.Outcome == nil || job.Outcome.Execution != client.ExecutionOutcomePartialFailure ||
			job.Outcome.DataQuality != client.DataQualityOutcomePassed ||
			job.Outcome.Publication != client.PublicationOutcomeRetained ||
			job.Outcome.PartialOutputPolicy != client.PartialOutputPolicyRetain ||
			job.Outcome.OutputCommitLifecycle != client.CommitLifecycleRetained {
			t.Fatalf("default retained partial outcome = %+v", job.Outcome)
		}
		rep, err := quality.LoadReport(d.jobDir(job.ID))
		if err != nil {
			t.Fatalf("load allowed partial quality report: %v", err)
		}
		if !rep.Passed || len(rep.Checks) != 1 || !rep.Checks[0].Passed {
			t.Fatalf("allowed partial quality report = %+v", rep)
		}
		check := rep.Checks[0]
		if check.Name != "maxFailureRatio" || check.Observed["datums"] != float64(2) ||
			check.Observed["failedDatums"] != float64(1) || check.Observed["failureRatio"] != 0.5 {
			t.Fatalf("allowed maxFailureRatio check = %+v", check)
		}
		// Conservative default: production stays untouched; the partial
		// revision is retained as a finished managed commit outside the branch.
		if got := st.HeadCommit(p.Name, "master"); got != "" {
			t.Fatalf("production output head advanced to %q on retained partial output", got)
		}
		open, err := st.LoadCommitByID(job.OutputCommit)
		if err != nil {
			t.Fatalf("load retained partial output commit %q: %v", job.OutputCommit, err)
		}
		if !open.Finished || open.Lifecycle != client.CommitLifecycleRetained ||
			open.ManagedJobID != job.ID || open.LifecycleReason == "" {
			t.Fatalf("retained partial output commit lifecycle = %+v", open)
		}
		if got, err := st.GetFile(job.OutputCommit, "result.txt"); err != nil || string(got) != "good" {
			t.Fatalf("retained partial output = %q, %v", got, err)
		}
		if _, err := os.Stat(st.RepoDir("quarantine")); !os.IsNotExist(err) {
			t.Fatalf("quarantine repo created for retained partial output: %v", err)
		}
		plRec, err := d.loadPipeline(p.Name)
		if err != nil {
			t.Fatal(err)
		}
		if plRec.LastQuality == nil || plRec.LastQuality.State != client.QualityStatePassed || !plRec.LastQuality.Passed {
			t.Fatalf("pipeline lastQuality after retained partial = %+v", plRec.LastQuality)
		}
	})

	t.Run("explicit publish policy advances production with partial output", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
		p := partialQualityPipeline("partial-publish", `{"maxFailureRatio":0.5,"partialOutput":{"onFailure":"publish"}}`)
		rpSavePipeline(t, d, p, 1)
		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateFailure {
			t.Fatalf("explicit publish partial job state = %q (%s), want failure", job.State, job.Reason)
		}
		if job.Outcome == nil || job.Outcome.Publication != client.PublicationOutcomePublished ||
			job.Outcome.PartialOutputPolicy != client.PartialOutputPolicyPublish ||
			job.Outcome.Execution != client.ExecutionOutcomePartialFailure ||
			job.Outcome.DataQuality != client.DataQualityOutcomePassed {
			t.Fatalf("explicit publish partial outcome = %+v", job.Outcome)
		}
		if got := st.HeadCommit(p.Name, "master"); got != job.OutputCommit || got == "" {
			t.Fatalf("explicit publish production head = %q, want %q", got, job.OutputCommit)
		}
		open, err := st.LoadCommitByID(job.OutputCommit)
		if err != nil {
			t.Fatal(err)
		}
		if !open.Finished || open.Lifecycle != "" {
			t.Fatalf("published partial commit lifecycle = %+v", open)
		}
		if got, err := st.GetFile(job.OutputCommit, "result.txt"); err != nil || string(got) != "good" {
			t.Fatalf("published partial output = %q, %v", got, err)
		}
	})

	t.Run("explicit quarantine policy copies partial output and suppresses production", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
		p := partialQualityPipeline("partial-quarantine", `{
			"maxFailureRatio":0.5,
			"partialOutput":{"onFailure":"quarantine"},
			"quarantine":{"repository":"quarantine","branch":"q-partial","pathPrefix":".quarantine"}
		}`)
		rpSavePipeline(t, d, p, 1)
		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateFailure {
			t.Fatalf("partial quarantine job state = %q (%s), want failure", job.State, job.Reason)
		}
		if job.Outcome == nil || job.Outcome.Publication != client.PublicationOutcomeQuarantined ||
			job.Outcome.PartialOutputPolicy != client.PartialOutputPolicyQuarantine ||
			job.Outcome.Quarantine == nil || job.Outcome.Quarantine.Commit == "" ||
			job.Outcome.Execution != client.ExecutionOutcomePartialFailure ||
			job.Outcome.DataQuality != client.DataQualityOutcomePassed {
			t.Fatalf("partial quarantine outcome = %+v", job.Outcome)
		}
		if got := st.HeadCommit(p.Name, "master"); got != "" {
			t.Fatalf("production output branch advanced to %q on quarantined partial output", got)
		}
		open, err := st.LoadCommitByID(job.OutputCommit)
		if err != nil {
			t.Fatal(err)
		}
		if !open.Finished || open.Lifecycle != client.CommitLifecycleAbandoned {
			t.Fatalf("quarantined partial output commit lifecycle = %+v", open)
		}
		qcommit := job.Outcome.Quarantine.Commit
		if got := st.HeadCommit("quarantine", "q-partial"); got != qcommit {
			t.Fatalf("partial quarantine head = %q, want %q", got, qcommit)
		}
		if got, err := st.GetFile(qcommit, ".quarantine/result.txt"); err != nil || string(got) != "good" {
			t.Fatalf("quarantined partial output = %q, %v", got, err)
		}
	})

	t.Run("no quality declaration preserves partial-output publication behavior", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
		p := partialQualityPipeline("partial-noq", "")
		rpSavePipeline(t, d, p, 1)

		job := qualityWaitJob(t, d, p.Name, c1, nil)
		waitTerminalDeliveries(t, d)
		if job.State != stateFailure {
			t.Fatalf("no-quality partial job state = %q (%s), want failure", job.State, job.Reason)
		}
		if job.Quality != nil {
			t.Fatalf("no-quality partial job has quality summary: %+v", job.Quality)
		}
		if _, err := os.Stat(filepath.Join(d.jobDir(job.ID), quality.ReportFileName)); !os.IsNotExist(err) {
			t.Fatalf("no-quality partial job wrote quality report: %v", err)
		}
		if got := st.HeadCommit(p.Name, "master"); got != job.OutputCommit || got == "" {
			t.Fatalf("no-quality partial production head = %q, want %q", got, job.OutputCommit)
		}
		if job.Outcome == nil || job.Outcome.Execution != client.ExecutionOutcomePartialFailure ||
			job.Outcome.DataQuality != client.DataQualityOutcomeSkipped ||
			job.Outcome.Publication != client.PublicationOutcomePublished {
			t.Fatalf("no-quality partial outcome = %+v", job.Outcome)
		}
		if got, err := st.GetFile(job.OutputCommit, "result.txt"); err != nil || string(got) != "good" {
			t.Fatalf("no-quality partial output = %q, %v", got, err)
		}
	})
}
