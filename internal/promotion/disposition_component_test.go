package promotion

import (
	"testing"

	"sandman/internal/disposition"
)

func testDispositionRecord() *disposition.Record {
	return &disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		ID:            "pd-1",
		RecordHash:    "record-hash",
		Format:        disposition.Format,
		Repo:          "data",
		OutputCommit:  "aaaa1111bbbb2222",
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind: disposition.ProducerJob, JobID: "job-1", Pipeline: "train", PipelineVersion: 2,
		},
		Execution:       disposition.Execution{State: disposition.StateSuccess, Outcome: "success"},
		Completeness:    disposition.CompletenessComplete,
		Reason:          disposition.Reason{Code: "producer_complete"},
		BlockingReasons: []string{},
		Publication: disposition.Publication{
			Outcome: disposition.PubPublished, OutputCommitLifecycle: disposition.LifecycleFinished,
		},
		Quality: disposition.Quality{EvidenceState: disposition.QualityPassed},
	}
}

func testDispositionGateInput(rec *disposition.Record) DispositionGateInput {
	return DispositionGateInput{
		JobID:                   "job-1",
		ProducerOutputCommit:    "aaaa1111bbbb2222",
		ProducerPipeline:        "train",
		ProducerPipelineVersion: 2,
		ProducerRecordAvailable: true,
		SourceRepo:              "data",
		SourceCommit:            "aaaa1111bbbb2222",
		Records:                 []*disposition.Record{rec},
		CommitLifecycle:         disposition.LifecycleFinished,
		Job: &DispositionGateJob{
			Present: true, State: disposition.StateSuccess,
		},
		Assessment: &DispositionGateAssessment{
			Present: true, SubjectJobID: "job-1", SubjectOutputCommit: "aaaa1111bbbb2222",
			ExecutionState: disposition.StateSuccess, ExecutionOutcome: "success",
		},
	}
}

func TestEvaluateDispositionGateMatrix(t *testing.T) {
	t.Run("complete published disposition is eligible", func(t *testing.T) {
		res := EvaluateDispositionGate(testDispositionGateInput(testDispositionRecord()))
		if res.Blocked || len(res.Reasons) != 0 {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("missing disposition fails closed", func(t *testing.T) {
		in := testDispositionGateInput(nil)
		in.Records = nil
		in.ProducerRecordAvailable = false
		res := EvaluateDispositionGate(in)
		if !res.Blocked || res.Status != OutcomeUnavailable ||
			!containsString(res.Reasons, "producer_disposition_missing") ||
			!containsString(res.Reasons, "producer_record_deleted") ||
			!containsString(res.Reasons, "producer_state_missing") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("scan issue blocks", func(t *testing.T) {
		in := testDispositionGateInput(nil)
		in.Issues = []DispositionGateIssue{{Code: "producer_disposition_unreadable", Reason: "bad json"}}
		res := EvaluateDispositionGate(in)
		if !res.Blocked || res.Status != OutcomeUnavailable ||
			!containsString(res.Reasons, "producer_disposition_unreadable") ||
			res.Detail != "producer_disposition_unreadable: bad json" {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("partial disposition carries recorded verdict", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.Completeness = disposition.CompletenessPartial
		rec.Reason = disposition.Reason{Code: "partial_output"}
		rec.BlockingReasons = []string{"partial_output", "producer_failed"}
		rec.Publication.Outcome = disposition.PubRetained
		res := EvaluateDispositionGate(testDispositionGateInput(rec))
		if !res.Blocked || res.Status != OutcomeFailed ||
			!containsString(res.Reasons, "partial_output") || !containsString(res.Reasons, "producer_failed") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("complete record with failed quality", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.Quality.EvidenceState = disposition.QualityFailed
		res := EvaluateDispositionGate(testDispositionGateInput(rec))
		if !res.Blocked || res.Status != OutcomeFailed ||
			!containsString(res.Reasons, "quality_rejected") ||
			!containsString(res.Reasons, "producer_disposition_mismatch") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("complete record with non-success execution", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.Execution.State = disposition.StateKilled
		rec.Execution.Outcome = "cancelled"
		rec.Publication.Outcome = disposition.PubSuppressed
		rec.Publication.OutputCommitLifecycle = disposition.LifecycleAbandoned
		in := testDispositionGateInput(rec)
		in.CommitLifecycle = disposition.LifecycleAbandoned
		in.Job.State = disposition.StateKilled
		in.Assessment.ExecutionState = disposition.StateKilled
		in.Assessment.ExecutionOutcome = "failure"
		res := EvaluateDispositionGate(in)
		if !res.Blocked || res.Status != OutcomeFailed ||
			!containsString(res.Reasons, "producer_killed") ||
			!containsString(res.Reasons, "not_published") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("lifecycle mismatch blocks", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.Publication.OutputCommitLifecycle = disposition.LifecycleAbandoned
		res := EvaluateDispositionGate(testDispositionGateInput(rec))
		if !res.Blocked || !containsString(res.Reasons, "producer_disposition_mismatch") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("assessment outcome mismatch blocks", func(t *testing.T) {
		in := testDispositionGateInput(testDispositionRecord())
		in.Assessment.ExecutionOutcome = "failure"
		res := EvaluateDispositionGate(in)
		if !res.Blocked || res.Status != OutcomeUnavailable ||
			!containsString(res.Reasons, "producer_disposition_mismatch") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("abandoned cancelled reason preserved", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.Completeness = disposition.CompletenessAbandoned
		rec.Execution.State = disposition.StateKilled
		rec.Execution.Outcome = "cancelled"
		rec.Reason = disposition.Reason{Code: "producer_cancelled"}
		rec.BlockingReasons = []string{"producer_cancelled", "producer_killed"}
		rec.Publication.Outcome = disposition.PubSuppressed
		rec.Publication.OutputCommitLifecycle = disposition.LifecycleAbandoned
		in := testDispositionGateInput(rec)
		in.CommitLifecycle = disposition.LifecycleAbandoned
		in.Job.State = disposition.StateKilled
		in.Assessment.ExecutionState = disposition.StateKilled
		in.Assessment.ExecutionOutcome = "failure"
		res := EvaluateDispositionGate(in)
		if !res.Blocked || res.Status != OutcomeFailed ||
			!containsString(res.Reasons, "producer_cancelled") ||
			!containsString(res.Reasons, "producer_killed") ||
			!containsString(res.Reasons, "not_published") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("unknown completeness fails closed", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.Completeness = disposition.CompletenessUnknown
		rec.Reason = disposition.Reason{Code: "producer_record_deleted"}
		rec.BlockingReasons = []string{"producer_disposition_unknown"}
		res := EvaluateDispositionGate(testDispositionGateInput(rec))
		if !res.Blocked || res.Status != OutcomeUnavailable ||
			!containsString(res.Reasons, "producer_disposition_unknown") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("mismatched subject blocks", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.OutputCommit = "ffff9999eeee8888"
		res := EvaluateDispositionGate(testDispositionGateInput(rec))
		if !res.Blocked || res.Status != OutcomeUnavailable ||
			!containsString(res.Reasons, "producer_disposition_mismatch") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("deleted producing job with complete record fails closed", func(t *testing.T) {
		in := testDispositionGateInput(testDispositionRecord())
		in.ProducerRecordAvailable = false
		in.Job = &DispositionGateJob{Present: false}
		res := EvaluateDispositionGate(in)
		if !res.Blocked || res.Status != OutcomeUnavailable ||
			!containsString(res.Reasons, "producer_record_deleted") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("unknown publication outcome blocks", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.Publication.Outcome = "mystery"
		res := EvaluateDispositionGate(testDispositionGateInput(rec))
		if !res.Blocked || !containsString(res.Reasons, "producer_disposition_mismatch") {
			t.Fatalf("result = %+v", res)
		}
	})
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
