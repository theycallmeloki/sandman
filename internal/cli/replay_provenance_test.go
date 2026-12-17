package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

// TestJobReplayCLIProvenanceHumanJSONAgreement covers the replay provenance
// surface: recorded version, cache policy/reason, executed/carried counts,
// identity evidence, and side-effect policy appear in both human and JSON
// output, and the command help carries the transform external-write
// warning.
func TestJobReplayCLIProvenanceHumanJSONAgreement(t *testing.T) {
	identity := client.ExecutionIdentity{
		PipelineVersion: 1, SpecCommit: "spec-v1", TransformHash: "thash",
		ImageDigest:         "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		ExecutionConfigHash: "chash",
	}
	policy := client.HistoricalSideEffectPolicy("replay-j1")
	result := client.ReplayResult{
		JobID: "r1", Pipeline: "p", State: "success", ReplayOf: "j1", Mode: client.ReplayModeFailedOnly,
		OutputBranch: "replay-j1", OutputCommit: "rout", Attempt: 2,
		Replayed: 1, Skipped: 1, Unreplayable: 0,
		PipelineVersion: 1, SpecCommit: "spec-v1",
		CachePolicy: "isolated-historical", CacheReason: "failed datums execute; carried from original",
		Executed: 1, Carried: 1, Identity: &identity, SideEffects: &policy,
		CarriedOutputs: []client.ReplayCarriedOutput{{
			DatumID: "a.txt", OriginalJobID: "j1", OriginalOutputCommit: "out1",
			Outcome: "success", Verified: true,
			Files:    []client.ReplayCarriedFile{{Path: "a.txt", Hash: "abc", Size: 3}},
			Identity: identity,
		}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/jobs/j1/replay":
			_ = json.NewEncoder(w).Encode(result)
		case r.Method == "GET" && r.URL.Path == "/api/v1/jobs/r1/wait":
			_ = json.NewEncoder(w).Encode(client.Job{ID: "r1", Pipeline: "p", State: "success", OutputCommit: "rout"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	human, errOut, code := runJobReproCLI(t, srv, "replay", "j1", "--failed-only")
	if code != 0 || errOut != "" {
		t.Fatalf("human replay exit=%d stderr=%s", code, errOut)
	}
	for _, want := range []string{
		"pipelineVersion=1", "specCommit=spec-v1", "cachePolicy=isolated-historical",
		"cacheReason=", "executed=1", "carried=1", "identity=",
		"sideEffects{historical=true", "egressEnabled=false", "statsEnabled=false",
		"dedupMode=isolated", "downstreamEnabled=false", "pipelineStateMutationsEnabled=false",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("human replay output missing %q:\n%s", want, human)
		}
	}

	out, errOut, code := runJobReproCLI(t, srv, "replay", "j1", "--failed-only", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("json replay exit=%d stderr=%s", code, errOut)
	}
	var doc struct {
		SchemaVersion   int                          `json:"schemaVersion"`
		PipelineVersion int                          `json:"pipelineVersion"`
		SpecCommit      string                       `json:"specCommit"`
		CachePolicy     string                       `json:"cachePolicy"`
		CacheReason     string                       `json:"cacheReason"`
		Executed        int                          `json:"executed"`
		Carried         int                          `json:"carried"`
		Identity        *client.ExecutionIdentity    `json:"identity"`
		CarriedOutputs  []client.ReplayCarriedOutput `json:"carriedOutputs"`
		SideEffects     *client.SideEffectPolicy     `json:"sideEffects"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode replay json: %v\n%s", err, out)
	}
	if doc.SchemaVersion != ReplayResultSchemaVersion || doc.PipelineVersion != 1 || doc.SpecCommit != "spec-v1" ||
		doc.CachePolicy != "isolated-historical" || doc.CacheReason == "" || doc.Executed != 1 || doc.Carried != 1 {
		t.Fatalf("json replay provenance = %+v", doc)
	}
	if doc.Identity == nil || doc.Identity.Key() != identity.Key() {
		t.Fatalf("json replay identity = %+v", doc.Identity)
	}
	if doc.SideEffects == nil || !doc.SideEffects.Equal(policy) {
		t.Fatalf("json replay sideEffects = %+v", doc.SideEffects)
	}
	if len(doc.CarriedOutputs) != 1 || doc.CarriedOutputs[0].DatumID != "a.txt" || !doc.CarriedOutputs[0].Verified {
		t.Fatalf("json carried outputs = %+v", doc.CarriedOutputs)
	}
	if len(doc.CarriedOutputs[0].Files) != 1 || doc.CarriedOutputs[0].Files[0].Size != 3 {
		t.Fatalf("json carried output file refs = %+v", doc.CarriedOutputs[0].Files)
	}

	long := newJobReplayCmd().Long
	for _, want := range []string{"Historical side-effect policy", "cannot sandbox", "external"} {
		if !strings.Contains(long, want) {
			t.Fatalf("replay help missing %q:\n%s", want, long)
		}
	}
}
