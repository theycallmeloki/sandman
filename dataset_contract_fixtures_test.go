package main

// Fixture-driven dataset contract/drift API boundary test (testdata/contracts).
// Applies checked-in contract fixtures through the real HTTP handlers, commits
// checked-in baseline/current dataset fixtures, evaluates drift through an
// active selector binding with an explicit baseline, and pins deterministic
// idempotent evaluation records without mutating the revision/branch head.
//
//	go test -count=1 -run '^TestDatasetContractFixture' .

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"sandman/client"
)

const datasetContractFixtureRoot = "testdata/contracts"

type datasetContractFixtureManifest struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
	Cases   []struct {
		ID            string            `json:"id"`
		Kind          string            `json:"kind"`
		Contract      string            `json:"contract"`
		Files         []string          `json:"files"`
		BaselineFiles []string          `json:"baselineFiles"`
		Outcome       string            `json:"outcome"`
		Complete      bool              `json:"complete"`
		Truncated     bool              `json:"truncated"`
		CheckStatuses map[string]string `json:"checkStatuses"`
		FindingCodes  []string          `json:"findingCodes"`
		GapCodes      []string          `json:"gapCodes"`
	} `json:"cases"`
}

func readDatasetContractFixture(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(datasetContractFixtureRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read contract fixture %s: %v", rel, err)
	}
	return string(raw)
}

func loadDatasetContractFixtureManifest(t *testing.T) datasetContractFixtureManifest {
	t.Helper()
	raw := readDatasetContractFixture(t, "expected-outcomes.json")
	var manifest datasetContractFixtureManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		t.Fatalf("decode contract fixture manifest: %v", err)
	}
	if manifest.Format != "sandman-dataset-contract-fixtures" || manifest.Version != 1 {
		t.Fatalf("contract fixture manifest format/version = %q/%d", manifest.Format, manifest.Version)
	}
	return manifest
}

func sortedContractFixtureStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func TestDatasetContractFixtureAPIEndToEnd(t *testing.T) {
	manifest := loadDatasetContractFixtureManifest(t)
	var driftCase *struct {
		ID            string            `json:"id"`
		Kind          string            `json:"kind"`
		Contract      string            `json:"contract"`
		Files         []string          `json:"files"`
		BaselineFiles []string          `json:"baselineFiles"`
		Outcome       string            `json:"outcome"`
		Complete      bool              `json:"complete"`
		Truncated     bool              `json:"truncated"`
		CheckStatuses map[string]string `json:"checkStatuses"`
		FindingCodes  []string          `json:"findingCodes"`
		GapCodes      []string          `json:"gapCodes"`
	}
	for i := range manifest.Cases {
		if manifest.Cases[i].ID == "drift-schema-and-distribution" {
			driftCase = &manifest.Cases[i]
			break
		}
	}
	if driftCase == nil {
		t.Fatal("fixture manifest missing drift-schema-and-distribution case")
	}
	if len(driftCase.Files) != 1 || len(driftCase.BaselineFiles) != 1 {
		t.Fatalf("drift fixture case files = %v baseline = %v", driftCase.Files, driftCase.BaselineFiles)
	}

	d := newExplainTestDaemon(t)
	h := contractTestHandler(d)

	// Apply the checked-in fixtures as immutable versions of the contract.
	for i, rel := range []string{"orders-v1.json", "orders-v2-compatible.json", driftCase.Contract} {
		body := readDatasetContractFixture(t, rel)
		code, resp := ctDo(t, h, "PUT", "/api/v1/contracts/orders", body)
		if code != http.StatusOK {
			t.Fatalf("apply %s status = %d body=%s", rel, code, resp)
		}
		var rec client.ContractRecord
		ctDecode(t, "apply "+rel, resp, &rec)
		if rec.Name != "orders" || rec.Version != i+1 || len(rec.Hash) != 64 {
			t.Fatalf("apply %s record = %+v", rel, rec)
		}
	}
	driftVersion := 3

	// Strict validation of an invalid checked-in fixture is reported without
	// persisting it.
	badBody := readDatasetContractFixture(t, "orders-invalid-unknown-field.json")
	code, resp := ctDo(t, h, "POST", "/api/v1/contracts/validate", badBody)
	if code != http.StatusOK {
		t.Fatalf("validate invalid fixture status = %d body=%s", code, resp)
	}
	var vrep client.ContractValidationReport
	ctDecode(t, "validate invalid fixture", resp, &vrep)
	if vrep.Valid || len(vrep.Diagnostics) == 0 || vrep.Diagnostics[0].Code != "unknown_field" {
		t.Fatalf("invalid fixture validation report = %+v", vrep)
	}

	// Commit checked-in baseline and drifted data revisions on one branch.
	baseline := datasetTestCommit(t, d, "orders-data", "master", map[string]string{
		"orders.csv": readDatasetContractFixture(t, driftCase.BaselineFiles[0]),
	}, nil, nil)
	current := datasetTestCommit(t, d, "orders-data", "master", map[string]string{
		"orders.csv": readDatasetContractFixture(t, driftCase.Files[0]),
	}, nil, nil)

	// Bind the drift contract version to the dataset selector.
	bindingBody, err := json.Marshal(client.ContractBinding{
		ID: "orders-drift", Contract: "orders@3",
		Selector:    client.ContractSelector{Repo: "orders-data", Branch: "master", PathGlob: "/*.csv"},
		Enforcement: "enforce",
	})
	if err != nil {
		t.Fatal(err)
	}
	code, resp = ctDo(t, h, "PUT", "/api/v1/contracts/bindings/orders-drift", string(bindingBody))
	if code != http.StatusOK {
		t.Fatalf("bind drift fixture status = %d body=%s", code, resp)
	}
	var binding client.ContractBinding
	ctDecode(t, "bind drift fixture", resp, &binding)
	if binding.Resolved == nil || binding.Resolved.Name != "orders" || binding.Resolved.Version != driftVersion ||
		binding.Selector.PathGlob != "*.csv" {
		t.Fatalf("binding = %+v", binding)
	}

	// Evaluate the current revision against the explicit baseline fixture
	// revision. Use a fixed evaluation time so the report identity is
	// deterministic across the two repeated requests.
	evalBody, err := json.Marshal(client.ContractEvaluateRequest{
		Repo: "orders-data", Ref: "master",
		Baseline:       "orders-data@" + baseline.ID,
		EvaluationTime: "2026-02-03T04:05:06Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	code, resp = ctDo(t, h, "POST", "/api/v1/contracts/evaluate", string(evalBody))
	if code != http.StatusOK {
		t.Fatalf("evaluate drift fixture status = %d body=%s", code, resp)
	}
	var ev client.ContractEvaluationRecord
	ctDecode(t, "evaluate drift fixture", resp, &ev)
	report := ev.Report
	if report.SchemaVersion != client.ContractSchemaVersion || ev.SchemaVersion != client.ContractSchemaVersion {
		t.Fatalf("schema versions = report %d record %d", report.SchemaVersion, ev.SchemaVersion)
	}
	if ev.Contract.Name != "orders" || ev.Contract.Version != driftVersion || len(ev.Contract.Hash) != 64 {
		t.Fatalf("evaluation contract = %+v", ev.Contract)
	}
	if ev.Revision.Repo != "orders-data" || ev.Revision.Commit != current.ID || report.Revision.Commit != current.ID {
		t.Fatalf("evaluation revision = record %+v report %+v", ev.Revision, report.Revision)
	}
	if report.PathGlob != "*.csv" || ev.PathGlob != "*.csv" {
		t.Fatalf("evaluation pathGlob = report %q record %q", report.PathGlob, ev.PathGlob)
	}
	if report.Baseline == nil || report.Baseline.Kind != "revision" ||
		report.Baseline.Revision == nil || report.Baseline.Revision.Commit != baseline.ID {
		t.Fatalf("evaluation baseline = %+v, want revision %s", report.Baseline, baseline.ID)
	}
	if report.Outcome != driftCase.Outcome || report.Complete != driftCase.Complete || report.Truncated != driftCase.Truncated {
		t.Fatalf("report outcome/complete/truncated = %s/%t/%t, want %s/%t/%t; findings=%+v gaps=%+v",
			report.Outcome, report.Complete, report.Truncated,
			driftCase.Outcome, driftCase.Complete, driftCase.Truncated, report.Findings, report.Gaps)
	}
	if ev.Outcome != report.Outcome || report.EvaluatedAt != "2026-02-03T04:05:06Z" {
		t.Fatalf("evaluation outcome/evaluatedAt = %q/%q", ev.Outcome, report.EvaluatedAt)
	}
	if len(ev.EvaluationID) != 64 || ev.EvaluationID != ev.EvaluationKey || report.EvaluationKey != ev.EvaluationKey ||
		len(ev.ReportHash) != 64 {
		t.Fatalf("evaluation identity = id %q key %q reportKey %q hash %q",
			ev.EvaluationID, ev.EvaluationKey, report.EvaluationKey, ev.ReportHash)
	}
	statuses := map[string]string{}
	for _, c := range report.Checks {
		statuses[c.Kind] = c.Status
	}
	if len(statuses) != len(driftCase.CheckStatuses) {
		t.Fatalf("check statuses = %v, want %v", statuses, driftCase.CheckStatuses)
	}
	for kind, want := range driftCase.CheckStatuses {
		if statuses[kind] != want {
			t.Fatalf("check %s status = %q, want %q (all=%v)", kind, statuses[kind], want, statuses)
		}
	}
	var findingCodes []string
	for _, f := range report.Findings {
		findingCodes = append(findingCodes, f.Code)
	}
	findingCodes = sortedContractFixtureStrings(findingCodes)
	if got, want := findingCodes, sortedContractFixtureStrings(driftCase.FindingCodes); len(got) != len(want) {
		t.Fatalf("finding codes = %v, want %v", got, want)
	} else {
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("finding codes = %v, want %v", got, want)
			}
		}
	}
	var gapCodes []string
	for _, g := range report.Gaps {
		gapCodes = append(gapCodes, g.Code)
	}
	gapCodes = sortedContractFixtureStrings(gapCodes)
	if got, want := gapCodes, sortedContractFixtureStrings(driftCase.GapCodes); len(got) != len(want) {
		t.Fatalf("gap codes = %v, want %v", got, want)
	} else {
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("gap codes = %v, want %v", got, want)
			}
		}
	}

	// Repeating the request is idempotent (same stored record) and leaves the
	// branch head and evaluation evidence untouched.
	code, resp = ctDo(t, h, "POST", "/api/v1/contracts/evaluate", string(evalBody))
	if code != http.StatusOK {
		t.Fatalf("repeat evaluate status = %d body=%s", code, resp)
	}
	var evAgain client.ContractEvaluationRecord
	ctDecode(t, "repeat evaluate", resp, &evAgain)
	if evAgain.EvaluationID != ev.EvaluationID || evAgain.EvaluationKey != ev.EvaluationKey ||
		evAgain.EvaluatedAt != ev.EvaluatedAt || evAgain.ReportHash != ev.ReportHash ||
		evAgain.Report.Outcome != report.Outcome {
		t.Fatalf("repeat evaluation changed identity: %+v vs %+v", evAgain, ev)
	}
	code, resp = ctDo(t, h, "GET", "/api/v1/contracts/evaluations/"+ev.EvaluationID, "")
	if code != http.StatusOK {
		t.Fatalf("get evaluation status = %d body=%s", code, resp)
	}
	var stored client.ContractEvaluationRecord
	ctDecode(t, "get evaluation", resp, &stored)
	if stored.EvaluationID != ev.EvaluationID || stored.ReportHash != ev.ReportHash || stored.Report.Outcome != report.Outcome {
		t.Fatalf("stored evaluation = %+v", stored)
	}
	if head, err := d.store.BranchHead("orders-data", "master"); err != nil || head != current.ID {
		t.Fatalf("evaluation mutated branch head: %q err=%v", head, err)
	}
	code, resp = ctDo(t, h, "GET", "/api/v1/contracts/status/orders", "")
	if code != http.StatusOK {
		t.Fatalf("contract status = %d body=%s", code, resp)
	}
	var cs client.ContractStatus
	ctDecode(t, "contract status", resp, &cs)
	if len(cs.Versions) != 3 || cs.Contract.Version != driftVersion ||
		len(cs.Bindings) != 1 || len(cs.Evaluations) != 1 ||
		cs.Evaluations[0].EvaluationID != ev.EvaluationID || cs.Evaluations[0].Outcome != report.Outcome {
		t.Fatalf("contract status = %+v", cs)
	}
}
