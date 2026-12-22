package contracts

// Permanent checked-in contract/drift fixture tests (testdata/contracts).
// These tests pin strict parsing diagnostics and canonical hashes, contract
// conformance, compatibility against a baseline contract, revision drift, and
// explicit missing-baseline evidence. The fixture manifest is also consumed
// by the root API boundary test and referenced by docs/guides/dataset-contracts.md.
//
//	go test -count=1 -run '^TestDatasetContractFixture' ./internal/contracts

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const contractFixtureRoot = "../../testdata/contracts"

type contractFixtureManifest struct {
	Format         string                `json:"format"`
	Version        int                   `json:"version"`
	Documentation  string                `json:"documentation"`
	ContractSchema string                `json:"contractSchema"`
	DriftSchema    string                `json:"driftSchema"`
	Note           string                `json:"note"`
	Cases          []contractFixtureCase `json:"cases"`
}

type contractFixtureCase struct {
	ID               string            `json:"id"`
	Kind             string            `json:"kind"`
	Document         string            `json:"document"`
	Valid            bool              `json:"valid"`
	ContractName     string            `json:"contractName"`
	Hash             string            `json:"hash"`
	DiagnosticCodes  []string          `json:"diagnosticCodes"`
	Contract         string            `json:"contract"`
	BaselineContract string            `json:"baselineContract"`
	PathGlob         string            `json:"pathGlob"`
	Files            []string          `json:"files"`
	BaselineFiles    []string          `json:"baselineFiles"`
	Outcome          string            `json:"outcome"`
	Complete         bool              `json:"complete"`
	Truncated        bool              `json:"truncated"`
	CheckStatuses    map[string]string `json:"checkStatuses"`
	FindingCodes     []string          `json:"findingCodes"`
	FindingSubjects  []string          `json:"findingSubjects"`
	GapCodes         []string          `json:"gapCodes"`
}

func loadContractFixtureManifest(t *testing.T) contractFixtureManifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(contractFixtureRoot, "expected-outcomes.json"))
	if err != nil {
		t.Fatalf("read contract fixture manifest: %v", err)
	}
	var manifest contractFixtureManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode contract fixture manifest: %v", err)
	}
	if manifest.Format != "sandman-dataset-contract-fixtures" || manifest.Version != 1 {
		t.Fatalf("contract fixture manifest format/version = %q/%d", manifest.Format, manifest.Version)
	}
	if manifest.Documentation != "docs/guides/dataset-contracts.md" ||
		manifest.ContractSchema != "docs/dataset-contract.schema.json" ||
		manifest.DriftSchema != "docs/dataset-drift.schema.json" {
		t.Fatalf("contract fixture manifest docs = %+v", manifest)
	}
	for _, rel := range []string{manifest.Documentation, manifest.ContractSchema, manifest.DriftSchema} {
		if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(rel))); err != nil {
			t.Fatalf("contract fixture manifest references missing %s: %v", rel, err)
		}
	}
	if len(manifest.Cases) == 0 {
		t.Fatal("contract fixture manifest has no cases")
	}
	return manifest
}

func readContractFixture(t *testing.T, rel string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(contractFixtureRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read contract fixture %s: %v", rel, err)
	}
	return raw
}

func fixtureFileSources(t *testing.T, rels []string) []FileSource {
	t.Helper()
	out := make([]FileSource, 0, len(rels))
	for _, rel := range rels {
		raw := readContractFixture(t, rel)
		out = append(out, fileSource(path.Base(rel), string(raw)))
	}
	return out
}

func parseFixtureContract(t *testing.T, rel string) (*client.DatasetContract, client.ContractRef) {
	t.Helper()
	raw := readContractFixture(t, rel)
	doc, rep := Parse(rel, raw)
	if !rep.Valid || len(rep.Diagnostics) != 0 {
		t.Fatalf("fixture contract %s rejected: %+v", rel, rep.Diagnostics)
	}
	return doc, client.ContractRef{Name: doc.Name, Version: 1, Hash: rep.Hash}
}

func uniqueSortedStrings(values []string) []string {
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

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func fixtureEvaluationInput(t *testing.T, tc contractFixtureCase) Input {
	t.Helper()
	doc, ref := parseFixtureContract(t, tc.Contract)
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	rev := client.DatasetRevisionRef{
		Repo: "orders", Ref: "master", Kind: "branch",
		Commit: "c111111111111111", Branch: "master",
	}
	in := Input{
		Contract: doc, ContractRef: ref, Revision: rev,
		PathGlob: tc.PathGlob, Files: fixtureFileSources(t, tc.Files),
		CommitTime:     time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
		EvaluationTime: at,
	}
	if tc.BaselineContract != "" {
		baseDoc, baseRef := parseFixtureContract(t, tc.BaselineContract)
		in.BaselineContract = baseDoc
		in.BaselineContractRef = &baseRef
		in.BaselineContractExplicit = true
	}
	if len(tc.BaselineFiles) > 0 {
		baseRev := client.DatasetRevisionRef{
			Repo: "orders", Ref: "c000000000000000", Kind: "commit",
			Commit: "c000000000000000", Branch: "master",
		}
		in.BaselineRevision = &BaselineRevision{
			Revision: baseRev, Files: fixtureFileSources(t, tc.BaselineFiles),
			CommitTime: time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC),
		}
	}
	return in
}

func checkStatusesByKind(checks []client.ContractCheckResult) map[string]string {
	out := make(map[string]string, len(checks))
	for _, c := range checks {
		out[c.Kind] = c.Status
	}
	return out
}

func TestDatasetContractFixtureCorpus(t *testing.T) {
	manifest := loadContractFixtureManifest(t)
	seen := map[string]bool{}
	for _, tc := range manifest.Cases {
		tc := tc
		if tc.ID == "" {
			t.Fatal("contract fixture case has empty id")
		}
		if seen[tc.ID] {
			t.Fatalf("duplicate contract fixture case id %q", tc.ID)
		}
		seen[tc.ID] = true
		t.Run(tc.ID, func(t *testing.T) {
			switch tc.Kind {
			case "parse":
				if tc.Document == "" {
					t.Fatal("parse case has no document")
				}
				raw := readContractFixture(t, tc.Document)
				doc, rep := Parse(tc.Document, raw)
				if rep.Valid != tc.Valid {
					t.Fatalf("%s valid = %t, want %t; diagnostics=%+v", tc.Document, rep.Valid, tc.Valid, rep.Diagnostics)
				}
				if tc.Valid {
					if doc == nil || doc.Name != tc.ContractName || len(rep.Hash) != 64 || rep.Hash != tc.Hash {
						t.Fatalf("%s parse result name=%q hash=%q, want name=%q hash=%q", tc.Document, docNameOrEmpty(doc), rep.Hash, tc.ContractName, tc.Hash)
					}
				} else {
					got := make([]string, 0, len(rep.Diagnostics))
					for _, d := range rep.Diagnostics {
						got = append(got, d.Code)
					}
					got = uniqueSortedStrings(got)
					want := uniqueSortedStrings(tc.DiagnosticCodes)
					if !equalStrings(got, want) {
						t.Fatalf("%s diagnostics = %v, want %v (all=%+v)", tc.Document, got, want, rep.Diagnostics)
					}
				}
			case "evaluate":
				in := fixtureEvaluationInput(t, tc)
				report := Evaluate(in)
				if report.Outcome != tc.Outcome {
					t.Fatalf("outcome = %s, want %s; findings=%+v gaps=%+v", report.Outcome, tc.Outcome, report.Findings, report.Gaps)
				}
				if report.Complete != tc.Complete || report.Truncated != tc.Truncated {
					t.Fatalf("complete/truncated = %t/%t, want %t/%t; gaps=%+v", report.Complete, report.Truncated, tc.Complete, tc.Truncated, report.Gaps)
				}
				gotStatuses := checkStatusesByKind(report.Checks)
				if len(gotStatuses) != len(tc.CheckStatuses) {
					t.Fatalf("check statuses = %v, want %v", gotStatuses, tc.CheckStatuses)
				}
				for kind, want := range tc.CheckStatuses {
					if got := gotStatuses[kind]; got != want {
						t.Fatalf("check %s status = %q, want %q (all=%v)", kind, got, want, gotStatuses)
					}
				}
				gotCodes := make([]string, 0, len(report.Findings))
				for _, f := range report.Findings {
					gotCodes = append(gotCodes, f.Code)
				}
				gotCodes = uniqueSortedStrings(gotCodes)
				wantCodes := uniqueSortedStrings(tc.FindingCodes)
				if !equalStrings(gotCodes, wantCodes) {
					t.Fatalf("finding codes = %v, want %v; findings=%+v", gotCodes, wantCodes, report.Findings)
				}
				if len(tc.FindingSubjects) > 0 {
					gotSubjects := make([]string, 0, len(report.Findings))
					for _, f := range report.Findings {
						gotSubjects = append(gotSubjects, f.Subject)
					}
					gotSubjects = uniqueSortedStrings(gotSubjects)
					wantSubjects := uniqueSortedStrings(tc.FindingSubjects)
					if !equalStrings(gotSubjects, wantSubjects) {
						t.Fatalf("finding subjects = %v, want %v; findings=%+v", gotSubjects, wantSubjects, report.Findings)
					}
				}
				gotGaps := make([]string, 0, len(report.Gaps))
				for _, g := range report.Gaps {
					gotGaps = append(gotGaps, g.Code)
				}
				gotGaps = uniqueSortedStrings(gotGaps)
				wantGaps := uniqueSortedStrings(tc.GapCodes)
				if !equalStrings(gotGaps, wantGaps) {
					t.Fatalf("gap codes = %v, want %v; gaps=%+v", gotGaps, wantGaps, report.Gaps)
				}
				if len(tc.BaselineFiles) > 0 {
					if report.Baseline == nil || report.Baseline.Kind != "revision" ||
						report.Baseline.Revision == nil || report.Baseline.Revision.Commit != "c000000000000000" {
						t.Fatalf("baseline = %+v, want revision c000000000000000", report.Baseline)
					}
				} else if report.Baseline != nil && report.Baseline.Kind == "revision" {
					t.Fatalf("unexpected revision baseline = %+v", report.Baseline)
				}
				if len(report.EvaluationKey) != 64 {
					t.Fatalf("evaluationKey = %q", report.EvaluationKey)
				}
			default:
				t.Fatalf("unknown contract fixture case kind %q", tc.Kind)
			}
		})
	}
}

func docNameOrEmpty(doc *client.DatasetContract) string {
	if doc == nil {
		return ""
	}
	return doc.Name
}

func TestDatasetContractFixtureDeterminism(t *testing.T) {
	manifest := loadContractFixtureManifest(t)
	evaluated := 0
	for _, tc := range manifest.Cases {
		if tc.Kind != "evaluate" {
			continue
		}
		evaluated++
		in := fixtureEvaluationInput(t, tc)
		first := Evaluate(in)
		if first.EvaluationKey == "" || len(first.EvaluationKey) != 64 {
			t.Fatalf("case %s evaluation key = %q", tc.ID, first.EvaluationKey)
		}
		// EvaluatedAt is fixed by EvaluationTime; everything else must be
		// byte-identical across repeated evaluations. Repeat enough times to
		// catch map-iteration order dependencies in distribution/PSI math.
		b1, err := json.Marshal(first)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 16 {
			again := Evaluate(in)
			if again.EvaluationKey != first.EvaluationKey {
				t.Fatalf("case %s evaluation key changed: %s vs %s", tc.ID, first.EvaluationKey, again.EvaluationKey)
			}
			b2, err := json.Marshal(again)
			if err != nil {
				t.Fatal(err)
			}
			if string(b1) != string(b2) {
				t.Fatalf("case %s evaluation is not deterministic (iteration %d):\n%s\n%s", tc.ID, i, b1, b2)
			}
		}
		// Report arrays are always JSON arrays, never null.
		raw := string(b1)
		for _, field := range []string{`"checks":null`, `"findings":null`, `"metrics":null`, `"gaps":null`} {
			if strings.Contains(raw, field) {
				t.Fatalf("case %s report contains %s", tc.ID, field)
			}
		}
	}
	if evaluated == 0 {
		t.Fatal("contract fixture manifest has no evaluate cases")
	}
}
