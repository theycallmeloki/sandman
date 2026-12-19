package quality

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/project"
)

func TestQualityContractPolicyAndReportHashes(t *testing.T) {
	q1 := &project.Quality{MinFiles: new(2), RequiredPaths: []string{"model.bin"}}
	q2 := &project.Quality{MinFiles: new(3), RequiredPaths: []string{"model.bin"}}
	h1, err := PolicyHash(q1)
	if err != nil || len(h1) != 64 {
		t.Fatalf("PolicyHash(q1) = %q err=%v", h1, err)
	}
	h1b, _ := PolicyHash(q1)
	if h1b != h1 {
		t.Fatalf("PolicyHash not deterministic: %q vs %q", h1, h1b)
	}
	h2, _ := PolicyHash(q2)
	if h2 == h1 {
		t.Fatalf("different policy blocks hashed identically: %s", h1)
	}
	if absent, err := PolicyHash(nil); err != nil || absent != "" {
		t.Fatalf("PolicyHash(nil) = %q err=%v", absent, err)
	}

	rep := Report{
		SchemaVersion: SchemaVersion,
		JobID:         "job-q",
		Pipeline:      "train",
		OutputCommit:  "1111222233334444",
		Passed:        true,
		Checks: []CheckResult{{
			Name: "minFiles", Type: TypeBuiltin, Builtin: project.QualityBuiltinMinFiles,
			Status: StatusPassed, Passed: true, Reason: "ok", Duration: "1ms", DurationMs: 1,
		}},
	}
	contract := &Contract{
		SchemaVersion:        ContractSchemaVersion,
		Required:             true,
		PolicyHash:           h1,
		Pipeline:             "train",
		PipelineVersion:      2,
		SpecCommit:           "spec-2",
		OutputCommit:         "1111222233334444",
		ExecutionPlanHash:    "plan-q",
		ExecutionIdentityKey: strings.Repeat("a", 64),
		JobID:                "job-q",
	}
	if err := PrepareContract(contract, &rep); err != nil {
		t.Fatal(err)
	}
	if contract.Outcome != OutcomePassed || contract.ReportHash == "" || rep.Contract == nil ||
		rep.Contract.ReportHash != contract.ReportHash {
		t.Fatalf("prepared contract = %+v report contract = %+v", contract, rep.Contract)
	}
	if err := VerifyReportContract(rep); err != nil {
		t.Fatalf("VerifyReportContract fresh report: %v", err)
	}
	// ReportHash ignores its own recorded hash (no circular dependency).
	repBefore, err := ReportHash(rep)
	if err != nil {
		t.Fatal(err)
	}
	rep.Contract.ReportHash = strings.Repeat("0", 64)
	repAfter, err := ReportHash(rep)
	if err != nil || repAfter != repBefore {
		t.Fatalf("ReportHash depends on ReportHash field: %q vs %q err=%v", repAfter, repBefore, err)
	}
	// Tampering with report content breaks verification against the bound hash.
	rep.Contract.ReportHash = contract.ReportHash
	rep.Checks[0].Passed = false
	rep.Checks[0].Status = StatusFailed
	if err := VerifyReportContract(rep); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered report verification error = %v", err)
	}

	// Failed outcome is derived and serialized as qualityContract.
	failed := Report{SchemaVersion: SchemaVersion, JobID: "job-q", Passed: false}
	fc := &Contract{
		SchemaVersion: ContractSchemaVersion, Required: true, PolicyHash: h1,
		JobID: "job-q", OutputCommit: "1111222233334444", ExecutionIdentityKey: strings.Repeat("b", 64),
	}
	if err := PrepareContract(fc, &failed); err != nil {
		t.Fatal(err)
	}
	if fc.Outcome != OutcomeFailed {
		t.Fatalf("failed contract outcome = %q", fc.Outcome)
	}
	b, err := json.Marshal(failed)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	qc, ok := doc["qualityContract"].(map[string]any)
	if !ok {
		t.Fatalf("serialized report missing qualityContract: %s", b)
	}
	for _, key := range []string{"required", "policyHash", "reportHash", "outcome", "jobId", "outputCommit", "executionIdentityKey"} {
		if _, ok := qc[key]; !ok {
			t.Fatalf("qualityContract missing %q: %v", key, qc)
		}
	}
	if qc["outcome"] != OutcomeFailed || qc["required"] != true {
		t.Fatalf("qualityContract values = %v", qc)
	}
}

func TestProtectedQualityEvidenceSurvivesOutsideScratch(t *testing.T) {
	state := t.TempDir()
	rep := Report{
		SchemaVersion: SchemaVersion, JobID: "job-p", Pipeline: "train",
		OutputCommit: "1111222233334444", Passed: true,
		Checks: []CheckResult{{
			Name: "minFiles", Type: TypeBuiltin, Status: StatusPassed, Passed: true, Duration: "0s",
		}},
	}
	contract := &Contract{
		SchemaVersion: ContractSchemaVersion, Required: true, PolicyHash: "policy-hash",
		JobID: "job-p", Pipeline: "train", OutputCommit: "1111222233334444",
	}
	if err := PrepareContract(contract, &rep); err != nil {
		t.Fatal(err)
	}
	if err := SaveProtectedReport(state, "job-p", rep); err != nil {
		t.Fatal(err)
	}
	path := ProtectedReportPath(state, "job-p")
	if !strings.HasPrefix(path, filepath.Join(state, "jobs", ProtectedReportDir)+string(filepath.Separator)) {
		t.Fatalf("protected report path = %q", path)
	}
	rel, err := filepath.Rel(filepath.Join(state, "jobs"), path)
	if err != nil {
		t.Fatal(err)
	}
	if first := strings.Split(filepath.ToSlash(rel), "/")[0]; first != ProtectedReportDir {
		t.Fatalf("protected report relative path = %q, want first component %q", rel, ProtectedReportDir)
	}
	for _, scratch := range scratchNamesForTest() {
		if strings.Contains("/"+filepath.ToSlash(rel)+"/", "/"+scratch+"/") {
			t.Fatalf("protected report path %q is inside scratch dir %q", path, scratch)
		}
	}
	// The mirror is independent of the job's local quality.json sidecar.
	if _, err := os.Stat(filepath.Join(state, "jobs", "job-p", ReportFileName)); !os.IsNotExist(err) {
		t.Fatalf("protected report unexpectedly wrote job sidecar: %v", err)
	}
	loaded, err := LoadProtectedReport(state, "job-p")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.JobID != rep.JobID || loaded.Contract == nil || loaded.Contract.ReportHash != contract.ReportHash {
		t.Fatalf("loaded protected report = %+v", loaded)
	}
	if err := VerifyReportContract(loaded); err != nil {
		t.Fatalf("verify loaded protected report: %v", err)
	}
	// Non-existent mirror is an explicit not-exist error.
	if _, err := LoadProtectedReport(state, "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing protected report error = %v", err)
	}
	// Path validation rejects traversal / empty identifiers.
	for _, bad := range []string{"", ".", "..", "../escape", "a/b"} {
		if p := ProtectedReportPath(state, bad); p != "" {
			t.Fatalf("ProtectedReportPath(%q) = %q, want empty", bad, p)
		}
	}
}

// scratchNamesForTest lists the job scratch subdirectories that retention
// may prune; protected evidence must never live beneath one.
func scratchNamesForTest() []string {
	return []string{"in", "out", "view", "datum", "tmp", "logs"}
}
