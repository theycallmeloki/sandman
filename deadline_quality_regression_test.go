package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/quality"
)

// TestDeadlineCancellationPrecedenceDeadlineDuringSlowFailingQualityCheckSettlesTimeout is the permanent
// deadline-cancellation regression fixture: a 200ms whole-job deadline expires while a slow
// failing custom quality check (10s timeout) is running. The job must settle
// killed with deterministic timeout evidence quickly, taking precedence over
// the interrupted quality failure, and timeout settlement must not write a
// quarantine commit.
func TestDeadlineCancellationPrecedenceDeadlineDuringSlowFailingQualityCheckSettlesTimeout(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := client.Pipeline{
		Name: "c7-deadline-quality",
		Transform: &client.Transform{
			Image:      "alpine:3.21",
			Cmd:        []string{"sh", "-c", `cat "$src/a.txt" > "$OUT/result.txt"`},
			JobTimeout: "200ms",
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*.txt"},
		Quality: json.RawMessage(`{
			"checks": [{"name": "slow-fail", "command": ["sh", "-c", "sleep 5; exit 1"], "timeout": "10s"}],
			"quarantine": {"repository": "quarantine", "branch": "q-deadline", "pathPrefix": ".quarantine"}
		}`),
	}
	rpSavePipeline(t, d, p, 1)
	start := time.Now()
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	elapsed := time.Since(start)

	if job.State != stateKilled {
		t.Fatalf("deadline-during-quality job state = %q (%s), want killed", job.State, job.Reason)
	}
	if !job.TimedOut || job.Timeout == nil || job.Timeout.SchemaVersion != client.JobTimeoutSchemaVersion ||
		job.Timeout.Configured != "200ms" || job.Timeout.DeadlineAt == "" || job.Timeout.ExpiredAt == "" ||
		!strings.HasPrefix(job.Timeout.Reason, "job_timeout:") {
		t.Fatalf("timeout evidence = timedOut=%t timeout=%+v reason=%q", job.TimedOut, job.Timeout, job.Reason)
	}
	if !strings.HasPrefix(job.Reason, "job_timeout:") {
		t.Fatalf("terminal reason = %q, want job_timeout precedence", job.Reason)
	}
	if strings.Contains(job.Reason, "quality gate failed") {
		t.Fatalf("quality failure overrode timeout precedence: %q", job.Reason)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("slow quality check outlived 200ms job deadline: elapsed %s", elapsed)
	}
	if job.Outcome == nil || job.Outcome.Execution != client.ExecutionOutcomeCancelled ||
		job.Outcome.DataQuality != client.DataQualityOutcomeUnavailable ||
		job.Outcome.Publication != client.PublicationOutcomePublished ||
		!strings.HasPrefix(job.Outcome.PublicationReason, "job_timeout:") {
		t.Fatalf("timeout outcome dimensions = %+v", job.Outcome)
	}
	// Killed output is the all-or-nothing empty terminal revision.
	if got := st.HeadCommit(p.Name, "master"); got != job.OutputCommit || got == "" {
		t.Fatalf("killed timeout production head = %q, want empty revision %q", got, job.OutputCommit)
	}
	cm, err := st.LoadCommitByID(job.OutputCommit)
	if err != nil {
		t.Fatal(err)
	}
	if !cm.Finished || !cm.Empty {
		t.Fatalf("killed timeout output commit = %+v, want finished empty", cm)
	}
	// Timeout precedence suppresses quarantine handling for the interrupted
	// quality evaluation.
	if got := st.HeadCommit("quarantine", "q-deadline"); got != "" {
		t.Fatalf("quarantine branch advanced to %q on timeout settlement", got)
	}
	if _, err := os.Stat(st.RepoDir("quarantine")); !os.IsNotExist(err) {
		t.Fatalf("quarantine repository exists after timeout settlement: %v", err)
	}
	rep, err := quality.LoadReport(d.jobDir(job.ID))
	if err != nil {
		t.Fatalf("load quality report: %v", err)
	}
	if rep.Passed || len(rep.Checks) != 1 || !rep.Checks[0].Timeout ||
		rep.Checks[0].Observed["jobDeadline"] != true ||
		rep.Checks[0].Limit["boundedByDeadline"] != true {
		t.Fatalf("interrupted quality report = %+v checks=%+v", rep, rep.Checks)
	}
	if rep.Quarantined || rep.Quarantine == nil || rep.Quarantine.Attempted || rep.Quarantine.Commit != "" {
		t.Fatalf("interrupted quality quarantine evidence = %+v", rep.Quarantine)
	}
	rec, err := d.loadJobRec(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Manifest == nil || rec.Manifest.Timeout == nil ||
		rec.Manifest.Timeout.ExpiredAt != rec.Timeout.ExpiredAt ||
		rec.Manifest.Outcome == nil || rec.Manifest.Outcome.Execution != client.ExecutionOutcomeCancelled {
		t.Fatalf("timeout manifest evidence = %+v", rec.Manifest)
	}
}

// TestDeadlineCancellationPrecedenceCancelDuringSlowQualityCheckPropagatesSettlement pins cancellation
// propagation through the quality phase: cancelling a job running a slow
// check kills the check and settles the job cancelled deterministically.
func TestDeadlineCancellationPrecedenceCancelDuringSlowQualityCheckPropagatesSettlement(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	marker := filepath.Join(t.TempDir(), "check-started")
	qJSON, err := json.Marshal(map[string]any{
		"checks": []any{map[string]any{
			"name":    "slow",
			"command": []string{"sh", "-c", "touch " + marker + " && sleep 5"},
			"timeout": "10s",
		}},
		"quarantine": map[string]any{
			"repository": "quarantine", "branch": "q-cancel", "pathPrefix": ".quarantine",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := client.Pipeline{
		Name: "c7-cancel-quality",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cat "$src/a.txt" > "$OUT/result.txt"`},
		},
		Input:   &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*.txt"},
		Quality: qJSON,
	}
	rpSavePipeline(t, d, p, 1)
	d.triggerForCommit(c1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("quality check never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	var jobID string
	for _, j := range d.mustListJobs() {
		if j.Pipeline == p.Name {
			jobID = j.ID
			break
		}
	}
	if jobID == "" {
		t.Fatal("running quality job not found")
	}
	cancelStart := time.Now()
	if err := d.cancelJob(jobID); err != nil {
		t.Fatalf("cancel job: %v", err)
	}
	if elapsed := time.Since(cancelStart); elapsed > 3*time.Second {
		t.Fatalf("cancel during quality took %s", elapsed)
	}
	rec, err := d.loadJobRec(jobID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != stateKilled || rec.Reason != reasonJobCancelled {
		t.Fatalf("cancelled quality job = %q (%s), want killed/%q", rec.State, rec.Reason, reasonJobCancelled)
	}
	if rec.TimedOut {
		t.Fatalf("cancelled quality job fabricated timeout evidence: %+v", rec.Timeout)
	}
	if rec.Outcome == nil || rec.Outcome.Execution != client.ExecutionOutcomeCancelled ||
		rec.Outcome.Publication != client.PublicationOutcomePublished {
		t.Fatalf("cancelled quality outcome = %+v", rec.Outcome)
	}
	if got := st.HeadCommit("quarantine", "q-cancel"); got != "" {
		t.Fatalf("quarantine branch advanced to %q on cancellation", got)
	}
}
