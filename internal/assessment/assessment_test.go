package assessment

import (
	"encoding/json"
	"strings"
	"testing"
)

func readyDoc() Assessment {
	return Assessment{
		SchemaVersion: SchemaVersion,
		RulesVersion:  RulesVersion,
		AssessedAt:    "2026-12-21T00:00:00Z",
		Subject: Subject{
			Repo: "train", Pipeline: "train", PipelineVersion: 1,
			SpecCommit: "spec1", JobID: "job-1", OutputCommit: "c000000000000001",
			OutputBranch: "master", ExecutionPlanHash: "planhash",
			ExecutionIdentityKey: "ident", ManifestID: "manifest-1",
		},
		Execution: Execution{State: ExecutionSuccess, Outcome: OutcomeSuccess},
		Datums:    Datums{Total: 1, Processed: 1, DatumResultsHash: new("drhash")},
		Quality: Quality{
			Declared: false, Required: false, EvidenceState: QualityAbsentPolicy,
			FailedChecks: []string{},
		},
		PublicationPolicy: PublicationPolicy{
			RequireValidEvidence: true, PartialOutputPolicy: "none",
		},
		Publication: Publication{
			Outcome: "published", OutputCommitLifecycle: new(LifecycleFinished),
		},
		Evidence: Evidence{Complete: true, Gaps: []Gap{}},
	}
}

func hasReasonCode(reasons []Reason, code string) bool {
	for _, r := range reasons {
		if r.Code == code && r.Blocking {
			return true
		}
	}
	return false
}

func TestFourthAuditRevisionAssessmentSealDecodeAndTamperDetection(t *testing.T) {
	a := readyDoc()
	Classify(&a)
	if a.Classification != ClassificationProductionReady || !a.ProductionEligible {
		t.Fatalf("classification/eligible = %s/%v reasons=%+v", a.Classification, a.ProductionEligible, a.Reasons)
	}
	if err := a.Seal(); err != nil {
		t.Fatal(err)
	}
	if len(a.ID) != 35 || !strings.HasPrefix(a.ID, "ra-") {
		t.Fatalf("id = %q", a.ID)
	}
	if len(a.AssessmentHash) != 64 {
		t.Fatalf("hash = %q", a.AssessmentHash)
	}
	raw, err := CanonicalJSON(a)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatalf("decode valid document: %v\n%s", err, raw)
	}
	if decoded.AssessmentHash != a.AssessmentHash || decoded.Classification != ClassificationProductionReady {
		t.Fatalf("decoded = %+v", decoded)
	}

	t.Run("tampered field", func(t *testing.T) {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		subj := m["subject"].(map[string]any)
		subj["outputCommit"] = "c000000000000002"
		tampered, _ := json.Marshal(m)
		if _, err := Decode(tampered); err == nil || !strings.Contains(err.Error(), "id") && !strings.Contains(err.Error(), "assessmentHash") {
			t.Fatalf("tampered document error = %v", err)
		}
	})

	t.Run("unknown field", func(t *testing.T) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		m["unexpected"] = true
		bad, _ := json.Marshal(m)
		if _, err := Decode(bad); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Fatalf("unknown field error = %v", err)
		}
	})

	t.Run("unsupported schema", func(t *testing.T) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		m["schemaVersion"] = 2
		bad, _ := json.Marshal(m)
		if _, err := Decode(bad); err == nil || !strings.Contains(err.Error(), "schemaVersion") {
			t.Fatalf("unsupported schema error = %v", err)
		}
	})

	t.Run("missing required field", func(t *testing.T) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		delete(m, "evidence")
		bad, _ := json.Marshal(m)
		if _, err := Decode(bad); err == nil || !strings.Contains(err.Error(), "missing required field") {
			t.Fatalf("missing field error = %v", err)
		}
	})

	t.Run("null array", func(t *testing.T) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		m["reasons"] = nil
		bad, _ := json.Marshal(m)
		if _, err := Decode(bad); err == nil || !strings.Contains(err.Error(), "array") {
			t.Fatalf("null array error = %v", err)
		}
	})
}

func TestFourthAuditRevisionAssessmentClassificationPrecedenceAndReasonSorting(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(*Assessment)
		want       string
		wantReason string
		eligible   bool
	}{
		{
			name: "quality rejection wins over execution failure",
			mutate: func(a *Assessment) {
				a.Quality.Declared, a.Quality.Required = true, true
				a.Quality.EvidenceState = QualityFailed
				a.Execution.State = ExecutionFailure
				a.Execution.Outcome = OutcomeFailure
			},
			want: ClassificationQualityRejected, wantReason: ReasonQualityRejected,
		},
		{
			name: "unverified wins over quality rejection",
			mutate: func(a *Assessment) {
				a.Quality.Declared, a.Quality.Required = true, true
				a.Quality.EvidenceState = QualityFailed
				a.Quality.EvidenceState = QualityUnavailable
				a.Evidence.Gaps = []Gap{{Code: ReasonQualityEvidenceUnavailable, Source: "quality", Message: "missing"}}
			},
			want: ClassificationUnverified, wantReason: ReasonQualityEvidenceUnavailable,
		},
		{
			name: "execution failure with partial output",
			mutate: func(a *Assessment) {
				a.Execution.State = ExecutionFailure
				a.Execution.Outcome = OutcomePartial
				a.Datums.PartialOutput = true
				a.Datums.Failed = 1
				a.Publication.Outcome = "retained"
				a.Publication.OutputCommitLifecycle = new(LifecycleRetain)
			},
			want: ClassificationExecutionFailed, wantReason: ReasonPartialOutput,
		},
		{
			name: "no output terminal success",
			mutate: func(a *Assessment) {
				a.Subject.OutputCommit = ""
				a.Publication.Outcome = "suppressed"
				a.Publication.OutputCommitLifecycle = nil
				a.Execution.ZeroDatumCategory = "legitimate_empty"
			},
			want: ClassificationNoOutput, wantReason: ReasonNoOutputCommit,
		},
		{
			name: "unpublished output",
			mutate: func(a *Assessment) {
				a.Publication.Outcome = "suppressed"
				a.Publication.OutputCommitLifecycle = new(LifecycleAbandon)
			},
			want: ClassificationNotPublished, wantReason: ReasonNotPublished,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := readyDoc()
			tc.mutate(&a)
			Classify(&a)
			if a.Classification != tc.want {
				t.Fatalf("classification = %s, want %s (reasons %+v gaps %+v)", a.Classification, tc.want, a.Reasons, a.Evidence.Gaps)
			}
			if a.ProductionEligible {
				t.Fatalf("non-ready classification reported eligible: %s", a.Classification)
			}
			if !hasReasonCode(a.Reasons, tc.wantReason) {
				t.Fatalf("reasons = %+v, want %s", a.Reasons, tc.wantReason)
			}
			if err := a.Seal(); err != nil {
				t.Fatal(err)
			}
			if err := Validate(&a); err != nil {
				t.Fatalf("validate classified document: %v", err)
			}
		})
	}
}
