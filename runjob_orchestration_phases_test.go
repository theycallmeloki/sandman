package main

// Phase-boundary and fault-injection tests for the decomposed orchestration
// phases: failed, abandoned, partial, cancelled, timed-out, and successful
// outputs each resolve an opened output commit exactly once.

import (
	"encoding/json"
	"errors"
	"testing"

	"sandman/internal/quality"
)

type stubQuality struct {
	report quality.Report
	err    error
	eval   int
}

func (s *stubQuality) EvaluateJobQuality(pipelineRec, *jobRec, string) (quality.Report, error) {
	s.eval++
	return s.report, s.err
}

func TestRunJobOrchestrationPhaseOutputDispositionExactlyOnce(t *testing.T) {
	cases := []struct {
		name                string
		setup               func(t *testing.T, rj *runningJob, orch *jobOrchestrator, pl *pipelineRec)
		wantSuccess         int
		wantExecution       int
		wantExecutionKilled bool
		wantFails           int
		wantStats           int
		wantAbandon         int
		wantRetain          int
		wantMerges          int
	}{
		{
			name: "successful output resolves once",
			setup: func(t *testing.T, rj *runningJob, orch *jobOrchestrator, pl *pipelineRec) {
				orch.dispatch = &stubDispatcher{}
			},
			wantSuccess: 1,
			wantStats:   1,
			wantMerges:  1,
		},
		{
			name: "failed datum resolves through execution failure once",
			setup: func(t *testing.T, rj *runningJob, orch *jobOrchestrator, pl *pipelineRec) {
				orch.dispatch = &stubDispatcher{
					failed: true,
					onDispatch: func(jx *jobExec) {
						jx.dedup["d1"] = datumState{Outcome: stateFailed, Reason: "exit 7"}
					},
				}
			},
			wantExecution: 1,
			wantMerges:    1,
		},
		{
			name: "timed-out output settles killed once",
			setup: func(t *testing.T, rj *runningJob, orch *jobOrchestrator, pl *pipelineRec) {
				orch.dispatch = &stubDispatcher{
					onDispatch: func(*jobExec) { rj.markTimedOut("coordinator") },
				}
			},
			wantExecution:       1,
			wantExecutionKilled: true,
		},
		{
			name: "cancelled output settles killed once",
			setup: func(t *testing.T, rj *runningJob, orch *jobOrchestrator, pl *pipelineRec) {
				orch.dispatch = &stubDispatcher{
					onDispatch: func(*jobExec) { rj.cancelled.Store(true) },
				}
			},
			wantExecution:       1,
			wantExecutionKilled: true,
			wantMerges:          1,
		},
		{
			name: "quality rejection abandons the output commit once",
			setup: func(t *testing.T, rj *runningJob, orch *jobOrchestrator, pl *pipelineRec) {
				orch.dispatch = &stubDispatcher{}
				orch.quality = &stubQuality{err: errors.New("quality scan failed")}
			},
			wantFails:   1,
			wantAbandon: 1,
			wantMerges:  1,
		},
		{
			name: "passing quality with failed datum retains partial output once",
			setup: func(t *testing.T, rj *runningJob, orch *jobOrchestrator, pl *pipelineRec) {
				pl.Pipeline.Quality = json.RawMessage(`{"minFiles":1,"partialOutput":{"onFailure":"retain"}}`)
				orch.dispatch = &stubDispatcher{
					failed: true,
					onDispatch: func(jx *jobExec) {
						jx.dedup["d1"] = datumState{Outcome: stateFailed, Reason: "exit 7"}
					},
				}
				orch.quality = &stubQuality{report: quality.Report{SchemaVersion: quality.SchemaVersion, Passed: true}}
			},
			wantFails:  1,
			wantRetain: 1,
			wantMerges: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, _, pl, id, rj, orch := newOrchestrationFixture(t, true)
			settlement := &recordingSettlement{}
			outputs := &stubOutputs{daemonJobOutputHandler: daemonJobOutputHandler{d: d}}
			orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
			orch.outputs = outputs
			orch.settlements = stubSettlementFactory{settlement: settlement}
			tc.setup(t, rj, orch, &pl)

			orch.Run(pl, nil, id, "", nil, rj)

			if settlement.successOutputs != tc.wantSuccess {
				t.Fatalf("SuccessOutput calls = %d, want %d", settlement.successOutputs, tc.wantSuccess)
			}
			if settlement.executionCalls != tc.wantExecution {
				t.Fatalf("ExecutionFailure calls = %d, want %d", settlement.executionCalls, tc.wantExecution)
			}
			if tc.wantExecution > 0 && len(settlement.executionKilled) != tc.wantExecution {
				t.Fatalf("ExecutionFailure killed evidence missing: %v", settlement.executionKilled)
			}
			if tc.wantExecution > 0 && settlement.executionKilled[0] != tc.wantExecutionKilled {
				t.Fatalf("ExecutionFailure killed = %t, want %t", settlement.executionKilled[0], tc.wantExecutionKilled)
			}
			if len(settlement.fails) != tc.wantFails {
				t.Fatalf("Fail calls = %v, want %d", settlement.fails, tc.wantFails)
			}
			if settlement.statsNotifications != tc.wantStats {
				t.Fatalf("NotifyStats calls = %d, want %d", settlement.statsNotifications, tc.wantStats)
			}
			if outputs.abandonCalls != tc.wantAbandon {
				t.Fatalf("AbandonOutputCommit calls = %d, want %d", outputs.abandonCalls, tc.wantAbandon)
			}
			if outputs.retainCalls != tc.wantRetain {
				t.Fatalf("RetainOutputCommit calls = %d, want %d", outputs.retainCalls, tc.wantRetain)
			}
			if outputs.merges != tc.wantMerges {
				t.Fatalf("Merge calls = %d, want %d", outputs.merges, tc.wantMerges)
			}
			if tc.wantSuccess+tc.wantExecution+tc.wantFails != 1 {
				t.Fatalf("test case %q must define exactly one terminal disposition", tc.name)
			}
			if !rj.timedOut.Load() && tc.name == "cancelled output settles killed once" && !rj.cancelled.Load() {
				t.Fatal("cancellation fault did not reach the running handle")
			}
		})
	}
}

func TestJobRunResolveOutputIgnoresDuplicateDisposition(t *testing.T) {
	r := &jobRun{id: "dup-job", pl: pipelineRec{}}
	calls := 0
	r.resolveOutput(func() { calls++ })
	r.resolveOutput(func() { calls++ })
	if calls != 1 {
		t.Fatalf("output disposition calls = %d, want exactly 1", calls)
	}
}
