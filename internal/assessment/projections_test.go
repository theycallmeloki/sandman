package assessment

import (
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/project"
	"sandman/internal/quality"
)

func TestProjectDatumCounts(t *testing.T) {
	t.Run("explicit counts win and ids form the total", func(t *testing.T) {
		got := ProjectDatumCounts(DatumEvidence{
			Processed:   2,
			Recovered:   1,
			Failed:      1,
			Skipped:     1,
			DatumIDs:    []string{"a", "b", ""},
			DatumStates: map[string]string{"c": datumStateSuccess},
			VisitDatumResults: func(visit func(string, string)) {
				visit("d", datumStateFailed)
			},
		})
		want := DatumCounts{Total: 4, Processed: 2, Recovered: 1, Failed: 1, Skipped: 1}
		if got != want {
			t.Fatalf("counts = %+v, want %+v", got, want)
		}
	})

	t.Run("fallback total from terminal counts when no ids", func(t *testing.T) {
		got := ProjectDatumCounts(DatumEvidence{Processed: 1, Failed: 2})
		want := DatumCounts{Total: 3, Processed: 1, Failed: 2}
		if got != want {
			t.Fatalf("counts = %+v, want %+v", got, want)
		}
	})

	t.Run("per-datum outcomes fill empty terminal counts with state precedence", func(t *testing.T) {
		got := ProjectDatumCounts(DatumEvidence{
			DatumIDs: []string{"a", "b", "c", "d", "e", "f"},
			DatumStates: map[string]string{
				"a": datumStateSuccess,
				"b": datumStateRecovered,
				"c": datumStateSkipped,
			},
			VisitDatumResults: func(visit func(string, string)) {
				visit("a", datumStateFailed) // DatumStates takes precedence.
				visit("d", datumStateFailure)
				visit("e", datumStateFailed)
				visit("f", "")
			},
		})
		want := DatumCounts{Total: 6, Processed: 1, Recovered: 1, Failed: 2, Skipped: 1}
		if got != want {
			t.Fatalf("counts = %+v, want %+v", got, want)
		}
	})

	t.Run("empty evidence stays zero", func(t *testing.T) {
		if got := ProjectDatumCounts(DatumEvidence{}); got != (DatumCounts{}) {
			t.Fatalf("counts = %+v, want zero", got)
		}
	})
}

func TestProjectContractSnapshot(t *testing.T) {
	if got := ProjectContractSnapshot(nil); got != nil {
		t.Fatalf("nil contract snapshot = %+v, want nil", got)
	}
	c := &quality.Contract{
		Required:             true,
		PolicyHash:           "policy",
		ReportHash:           "report",
		Outcome:              quality.OutcomePassed,
		JobID:                "job-1",
		Pipeline:             "p",
		PipelineVersion:      3,
		SpecCommit:           "spec",
		OutputCommit:         "out",
		ExecutionPlanHash:    "plan",
		ExecutionIdentityKey: "exec",
	}
	got := ProjectContractSnapshot(c)
	want := &ContractSnapshot{
		SchemaVersion:        quality.ContractSchemaVersion,
		Required:             true,
		PolicyHash:           "policy",
		ReportHash:           "report",
		Outcome:              quality.OutcomePassed,
		JobID:                "job-1",
		Pipeline:             "p",
		PipelineVersion:      3,
		SpecCommit:           "spec",
		OutputCommit:         "out",
		ExecutionPlanHash:    "plan",
		ExecutionIdentityKey: "exec",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot = %+v, want %+v", got, want)
	}
	c.SchemaVersion = 7
	if got := ProjectContractSnapshot(c); got.SchemaVersion != 7 {
		t.Fatalf("explicit schemaVersion = %d, want 7", got.SchemaVersion)
	}
}

func TestProjectQuarantinePolicy(t *testing.T) {
	if got := ProjectQuarantinePolicy(nil); got != nil {
		t.Fatalf("nil quality policy = %+v, want nil", got)
	}
	if got := ProjectQuarantinePolicy(&project.Quality{}); got != nil {
		t.Fatalf("absent quarantine policy = %+v, want nil", got)
	}
	got := ProjectQuarantinePolicy(&project.Quality{Quarantine: &project.QualityQuarantine{
		Repository: "qrepo",
		Branch:     "qbranch",
		PathPrefix: "prefix",
	}})
	want := &QuarantinePolicy{
		Enabled:    true,
		OnFailure:  project.QualityOnFailureQuarantine,
		Repository: "qrepo",
		Branch:     "qbranch",
		PathPrefix: "prefix",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("policy = %+v, want %+v", got, want)
	}
	disabled := false
	got = ProjectQuarantinePolicy(&project.Quality{Quarantine: &project.QualityQuarantine{
		Enabled:   &disabled,
		OnFailure: project.QualityOnFailureFail,
	}})
	if got.Enabled || got.OnFailure != project.QualityOnFailureFail {
		t.Fatalf("explicit policy = %+v, want disabled/fail", got)
	}
}

func TestProjectQuarantineEvidence(t *testing.T) {
	if got := ProjectQuarantineEvidence(nil); got != nil {
		t.Fatalf("nil evidence = %+v, want nil", got)
	}
	long := strings.Repeat("x", 600)
	got := ProjectQuarantineEvidence(&client.QualityQuarantineEvidence{
		Enabled:    true,
		Policy:     "quarantine",
		Attempted:  true,
		Repository: "qrepo",
		Branch:     "qbranch",
		PathPrefix: "prefix",
		Commit:     "qcommit",
		Error:      "  " + long + "  ",
		Historical: true,
	})
	want := &QuarantineEvidence{
		Enabled:    true,
		Policy:     "quarantine",
		Attempted:  true,
		Repository: "qrepo",
		Branch:     "qbranch",
		PathPrefix: "prefix",
		Commit:     "qcommit",
		Error:      long[:512],
		Historical: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("evidence mismatch: got %+v want %+v", got, want)
	}
}
