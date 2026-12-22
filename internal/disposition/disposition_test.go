package disposition

import (
	"encoding/json"
	"strings"
	"testing"
)

func testRecord() Record {
	return Record{
		SchemaVersion: SchemaVersion,
		Format:        Format,
		Repo:          "out",
		OutputCommit:  "commit-1",
		OutputBranch:  "master",
		Ownership:     OwnershipManaged,
		Producer: Producer{
			Kind:     ProducerJob,
			JobID:    "job-1",
			Pipeline: "out",
		},
		Execution: Execution{
			State:   StateFailure,
			Outcome: "partial_failure",
			Datums:  Datums{Total: 2, Processed: 1, Failed: 1, PartialOutput: true},
		},
		Completeness:    CompletenessPartial,
		Reason:          Reason{Code: "partial_output", Message: "partial output retained"},
		BlockingReasons: []string{"partial_output", "producer_failed"},
		Publication:     Publication{Outcome: PubRetained, OutputCommitLifecycle: LifecycleRetained},
		Quality:         Quality{EvidenceState: QualityAbsentPolicy, FailedChecks: []string{}},
		Inputs:          Inputs{Bindings: []Binding{}, InputCommits: []string{}},
		Digests:         Digests{Scheme: DigestScheme},
		Timestamps:      Timestamps{FinishedAt: "2026-01-01T00:00:00Z", RecordedAt: "2026-01-01T00:00:00Z"},
		Source:          SourceSettlement,
	}
}

func TestSealDecodeAndDeterministicIdentity(t *testing.T) {
	rec := testRecord()
	if err := rec.Seal(); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if !strings.HasPrefix(rec.ID, "pd-") || len(rec.ID) != 35 {
		t.Fatalf("id = %q", rec.ID)
	}
	if got := ComputeID("out", "commit-1", ProducerJob, "job-1"); got != rec.ID {
		t.Fatalf("ComputeID = %q, want %q", got, rec.ID)
	}
	b, err := CanonicalJSON(rec)
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	decoded, err := Decode(b)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if decoded.RecordHash != rec.RecordHash || decoded.ID != rec.ID {
		t.Fatalf("decoded identity = %s/%s", decoded.ID, decoded.RecordHash)
	}
	if decoded.FileName() != "job-job-1.json" {
		t.Fatalf("filename = %q", decoded.FileName())
	}
	// Arrays serialize as [] and nullable digest pointers as null.
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["blockingReasons"].([]any); !ok {
		t.Fatalf("blockingReasons is not an array: %T", raw["blockingReasons"])
	}
	dig := raw["digests"].(map[string]any)
	if v, ok := dig["qualityReport"]; !ok || v != nil {
		t.Fatalf("qualityReport = %v (present=%t), want explicit null", v, ok)
	}
	// Tampering any sealed field is refused.
	decoded.Reason.Message = "changed"
	changed, _ := json.Marshal(decoded)
	if _, err := Decode(changed); err == nil {
		t.Fatal("tampered record decoded without error")
	}
}

func TestDecodeRefusesUnsupportedAndMalformedDocuments(t *testing.T) {
	rec := testRecord()
	if err := rec.Seal(); err != nil {
		t.Fatal(err)
	}
	base, _ := CanonicalJSON(rec)

	var m map[string]any
	if err := json.Unmarshal(base, &m); err != nil {
		t.Fatal(err)
	}
	m["schemaVersion"] = 2
	other, _ := json.Marshal(m)
	if _, err := Decode(other); err == nil || !strings.Contains(err.Error(), "unsupported schemaVersion") {
		t.Fatalf("newer schema error = %v", err)
	}

	unknown := append([]byte{}, base[:len(base)-1]...)
	unknown = append(unknown, []byte(`,"futureField":true}`)...)
	if _, err := Decode(unknown); err == nil {
		t.Fatal("unknown field decoded without error")
	}

	nullArray := strings.Replace(string(base), `"blockingReasons":["partial_output","producer_failed"]`, `"blockingReasons":null`, 1)
	if _, err := Decode([]byte(nullArray)); err == nil {
		t.Fatal("null array decoded without error")
	}

	unsupported := rec
	unsupported.Completeness = CompletenessComplete
	unsupported.BlockingReasons = []string{"partial_output"}
	unsupported.Normalize()
	if err := unsupported.Seal(); err != nil {
		t.Fatal(err)
	}
	if err := Validate(&unsupported); err == nil {
		t.Fatal("complete disposition with blocking reasons validated")
	}
}
