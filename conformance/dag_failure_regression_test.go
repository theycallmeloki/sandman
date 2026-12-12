// Regression: a failure propagating through a linear chain must reach
// every downstream stage, not just the one immediately after the failing
// transform. The propagated-failure branch in runJob records its terminal
// state and finishes an empty output commit but never triggers the next
// stage, so a five-stage chain used to settle at C: D and E were never
// scheduled at all.
package conformance

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

// TestFailurePropagationReachesAllDownstreamStages — in A → B → C → D → E,
// B's transform exits non-zero. A must succeed; B, C, D and E must each
// settle failure. B fails from its own datum, C/D/E fail with an
// upstream-job (propagated) reason, and every one of them gets a job.
func TestFailurePropagationReachesAllDownstreamStages(t *testing.T) {
	repo := uniq(t)
	mustRepo(t, repo)

	// One pipeline per stage; B's transform fails whenever the trigger
	// file appears (the same trigger pattern as the three-stage DAG test,
	// extended past the stage that short-circuits downstream).
	labels := []string{"A", "B", "C", "D", "E"}
	stages := make([]string, len(labels))
	prev := repo
	for i := range stages {
		stages[i] = uniq(t)
		tr := &client.Transform{Image: "alpine:3.21"}
		if i == 1 {
			tr.Cmd = []string{"sh", "-c", fmt.Sprintf(
				"if [ -f ${%s}/trigger ]; then exit 1; fi; cp -r ${%s}/* ${OUT}/", prev, prev)}
		}
		mustPipeline(t, client.Pipeline{
			Name:      stages[i],
			Transform: tr,
			Input:     &client.Input{Repo: prev, Glob: "/*"},
		})
		prev = stages[i]
	}

	commitFiles(t, repo, "master", map[string]string{"file": "data", "trigger": "boom"})

	describe := func(outcomes map[string]dagFailureOutcome) string {
		parts := make([]string, 0, len(stages))
		for i, name := range stages {
			o := outcomes[name]
			if o.jobs == 0 {
				parts = append(parts, labels[i]+"=<no job>")
				continue
			}
			parts = append(parts, fmt.Sprintf("%s=%s(%q)", labels[i], o.state, o.reason))
		}
		return strings.Join(parts, "; ")
	}

	// Wait for the stages through the first propagated failure (A → B →
	// C). These settle under both the buggy and the fixed build; the
	// regression is whether C's failure goes on to schedule D and E.
	for i := range 3 {
		if !dagFailureAwaitTerminal(t, stages[i], 60*time.Second) {
			t.Fatalf("timed out waiting for stage %s to settle: %s",
				labels[i], describe(dagFailureOutcomes(t, stages)))
		}
	}

	// Give the trigger watcher a bounded window to schedule and settle the
	// remaining stages. A correct build reaches D and E well inside it;
	// the buggy build has no pending trigger at all and this simply times
	// out with D and E missing.
	outcomes := dagFailureOutcomes(t, stages)
	grace := time.Now().Add(testTimeout(10 * time.Second))
	for !dagFailureAllTerminal(outcomes, stages) {
		if time.Now().After(grace) {
			break
		}
		time.Sleep(100 * time.Millisecond)
		outcomes = dagFailureOutcomes(t, stages)
	}

	if o := outcomes[stages[0]]; o.jobs != 1 || o.state != "success" {
		t.Fatalf("stage A must execute and succeed: %s", describe(outcomes))
	}
	b := outcomes[stages[1]]
	if b.jobs != 1 || b.state != "failure" {
		t.Fatalf("stage B must execute and fail: %s", describe(outcomes))
	}
	if b.reason == "" {
		t.Fatalf("stage B failed without a reason: %s", describe(outcomes))
	}
	if strings.HasPrefix(b.reason, "upstream job ") {
		t.Fatalf("stage B must fail from its own transform, not upstream propagation: %s", describe(outcomes))
	}

	// C, D, E: each must be scheduled exactly once and fail with the
	// upstream-job reason. On the regression D and E have no job at all.
	for i, label := range labels[2:] {
		o := outcomes[stages[i+2]]
		if o.jobs == 0 {
			t.Fatalf("stage %s was never scheduled: the propagated failure did not trigger it; %s",
				label, describe(outcomes))
		}
		if o.jobs != 1 {
			t.Fatalf("stage %s has %d jobs, want exactly 1 per wave: %s", label, o.jobs, describe(outcomes))
		}
		if o.state != "failure" {
			t.Fatalf("stage %s state = %s, want failure: %s", label, o.state, describe(outcomes))
		}
		if !strings.HasPrefix(o.reason, "upstream job ") {
			t.Fatalf("stage %s reason = %q, want an upstream-job failure reason: %s",
				label, o.reason, describe(outcomes))
		}
	}
}

// dagFailureOutcome is the observable settle state of one stage.
type dagFailureOutcome struct {
	jobs   int
	state  string
	reason string
}

// dagFailureOutcomes reads each stage's newest job (the API orders jobs
// newest first). A stage with no job yet reports jobs=0.
func dagFailureOutcomes(t *testing.T, stages []string) map[string]dagFailureOutcome {
	t.Helper()
	out := make(map[string]dagFailureOutcome, len(stages))
	for _, name := range stages {
		js, err := c.ListJobsFiltered(client.JobFilter{Pipeline: name})
		if err != nil {
			t.Fatalf("list jobs of stage %s: %v", name, err)
		}
		o := dagFailureOutcome{jobs: len(js)}
		if len(js) > 0 {
			o.state = js[0].State
			o.reason = js[0].Reason
		}
		out[name] = o
	}
	return out
}

func dagFailureAllTerminal(outcomes map[string]dagFailureOutcome, stages []string) bool {
	for _, name := range stages {
		o := outcomes[name]
		if o.jobs == 0 || o.state == "running" || o.state == "queued" {
			return false
		}
	}
	return true
}

// dagFailureAwaitTerminal waits until the pipeline has a job in a terminal
// state (the list is newest-first, so its head is the job that matters).
func dagFailureAwaitTerminal(t *testing.T, pipeline string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(testTimeout(timeout))
	for {
		js, err := c.ListJobsFiltered(client.JobFilter{Pipeline: pipeline})
		if err != nil {
			t.Fatalf("list jobs of pipeline %s: %v", pipeline, err)
		}
		if len(js) > 0 && js[0].State != "running" && js[0].State != "queued" {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}
