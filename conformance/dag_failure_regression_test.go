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
// exactly one stage's transform exits non-zero (the trigger file reaches
// its input). For each failing position, every stage before it must
// execute and succeed; the failing stage must execute and fail from its
// own datum; and every stage after it must be scheduled exactly once and
// fail with an upstream-job (propagated) reason without executing. A
// failure at A has no upstream stages and a failure at E has no downstream
// stages, so the table covers both ends of the propagation.
func TestFailurePropagationReachesAllDownstreamStages(t *testing.T) {
	labels := []string{"A", "B", "C", "D", "E"}
	for failAt := range labels {
		t.Run("failing_"+labels[failAt], func(t *testing.T) {
			repo := uniq(t)
			mustRepo(t, repo)

			// One pipeline per stage. Every transform copies its input
			// through except the failing stage, which exits non-zero
			// whenever the trigger file reaches its input (the same
			// trigger pattern as the three-stage DAG test).
			stages := make([]string, len(labels))
			prev := repo
			for i := range stages {
				stages[i] = uniq(t)
				tr := &client.Transform{Image: "alpine:3.21"}
				if i == failAt {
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

			cm := commitFiles(t, repo, "master", map[string]string{"file": "data", "trigger": "boom"})

			// The flush is the terminal-state wait: it blocks until the
			// commit's whole downstream closure is terminal and stable, so
			// the assertions below never race a stage that is still being
			// scheduled. On the regression the closure never grows past
			// the first propagated hop, so the flush times out with the
			// later stages missing.
			_, flushErr := c.Flush(cm.ID, 30*time.Second)
			outcomes := dagFailureOutcomes(t, stages)
			describe := func() string {
				parts := make([]string, 0, len(stages))
				for i, name := range stages {
					o := outcomes[name]
					if o.jobs == 0 {
						parts = append(parts, labels[i]+"=<no job>")
						continue
					}
					parts = append(parts, fmt.Sprintf("%s=%s(exec=%t failed=%d reason=%q)",
						labels[i], o.state, o.executed, o.failedDatums, o.reason))
				}
				return strings.Join(parts, "; ")
			}
			if flushErr != nil {
				t.Fatalf("flush of the failing commit: %v; %s", flushErr, describe())
			}

			for i, label := range labels {
				o := outcomes[stages[i]]
				if o.jobs == 0 {
					t.Fatalf("stage %s was never scheduled: %s", label, describe())
				}
				if o.jobs != 1 {
					t.Fatalf("stage %s has %d jobs, want exactly 1 per wave: %s",
						label, o.jobs, describe())
				}
				switch {
				case i < failAt:
					if o.state != "success" {
						t.Fatalf("upstream stage %s state = %s, want success: %s",
							label, o.state, describe())
					}
					if !o.executed {
						t.Fatalf("upstream stage %s never executed: %s", label, describe())
					}
				case i == failAt:
					if o.state != "failure" {
						t.Fatalf("failing stage %s state = %s, want failure: %s",
							label, o.state, describe())
					}
					if !o.executed {
						t.Fatalf("failing stage %s never executed; it must fail from its own datum, not by propagation: %s",
							label, describe())
					}
					if o.failedDatums == 0 {
						t.Fatalf("failing stage %s has no failed datum: %s", label, describe())
					}
					if o.reason == "" {
						t.Fatalf("failing stage %s failed without a reason: %s", label, describe())
					}
					if strings.HasPrefix(o.reason, "upstream job ") {
						t.Fatalf("failing stage %s must fail from its own transform, not upstream propagation: %s",
							label, describe())
					}
				default:
					if o.state != "failure" {
						t.Fatalf("downstream stage %s state = %s, want failure: %s",
							label, o.state, describe())
					}
					if o.executed {
						t.Fatalf("downstream stage %s executed; a propagated failure must not run work: %s",
							label, describe())
					}
					if !strings.HasPrefix(o.reason, "upstream job ") {
						t.Fatalf("downstream stage %s reason = %q, want an upstream-job failure reason: %s",
							label, o.reason, describe())
					}
				}
			}
		})
	}
}

// dagFailureOutcome is the observable settle state of one stage.
type dagFailureOutcome struct {
	jobs         int
	state        string
	reason       string
	executed     bool // ExecutionStarted set: the job actually executed
	failedDatums int  // datums the job recorded failed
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
			o.executed = js[0].ExecutionStarted != ""
			o.failedDatums = js[0].Failed
		}
		out[name] = o
	}
	return out
}
