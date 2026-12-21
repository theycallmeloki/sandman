package contracts

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const validCSVContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders",
  "description": "orders dataset",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"},
      {"name": "score", "type": "float64", "required": false, "nullable": true}
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {
    "recordCount": {"min": 1, "max": 10},
    "fieldExpectations": {"id": {"unique": true}}
  }
}`

func TestParseStrictValidationAndCanonicalHash(t *testing.T) {
	doc, rep := Parse("orders.json", []byte(validCSVContract))
	if !rep.Valid || len(rep.Diagnostics) != 0 {
		t.Fatalf("valid contract rejected: %+v", rep.Diagnostics)
	}
	if doc == nil || doc.Name != "orders" || len(rep.Hash) != 64 || rep.Name != "orders" {
		t.Fatalf("parse result = %+v hash=%s", doc, rep.Hash)
	}
	// Whitespace and key-order variance must not change the canonical hash.
	reordered := `{"kind":"DatasetContract","apiVersion":"sandman.contracts/v1","name":"orders","description":"orders dataset","format":{"type":"csv"},"schema":{"fields":[{"name":"id","type":"int64"},{"name":"name","type":"string"},{"name":"score","type":"float64","required":false,"nullable":true}],"primaryKey":["id"]},"compatibility":{"mode":"backward"},"expectations":{"recordCount":{"min":1,"max":10},"fieldExpectations":{"id":{"unique":true}}}}`
	_, rep2 := Parse("orders.json", []byte(reordered))
	if !rep2.Valid || rep2.Hash != rep.Hash {
		t.Fatalf("canonical hash mismatch: %s vs %s diagnostics=%+v", rep.Hash, rep2.Hash, rep2.Diagnostics)
	}

	cases := []struct {
		name string
		doc  string
		code string
		path string
	}{
		{"unknown field", strings.Replace(validCSVContract, `"name": "orders",`, `"name": "orders", "bogus": true,`, 1), "unknown_field", "bogus"},
		{"duplicate key", strings.Replace(validCSVContract, `"name": "orders",`, `"name": "orders", "name": "other",`, 1), "duplicate_key", "name"},
		{"structured requires schema", `{"apiVersion":"sandman.contracts/v1","kind":"DatasetContract","name":"x","format":{"type":"csv"},"compatibility":{"mode":"backward"},"expectations":{}}`, "missing_required", "schema"},
		{"duplicate field", `{"apiVersion":"sandman.contracts/v1","kind":"DatasetContract","name":"x","format":{"type":"json"},"schema":{"fields":[{"name":"a","type":"string"},{"name":"a","type":"string"}]},"compatibility":{"mode":"backward"},"expectations":{}}`, "duplicate_name", "schema.fields[1].name"},
		{"bad type", strings.Replace(validCSVContract, `"name": "id", "type": "int64"`, `"name": "id", "type": "decimal_bad"`, 1), "invalid_value", "schema.fields[0].type"},
		{"bad decimal", `{"apiVersion":"sandman.contracts/v1","kind":"DatasetContract","name":"x","format":{"type":"json"},"schema":{"fields":[{"name":"a","type":{"type":"decimal","precision":4,"scale":5}}]},"compatibility":{"mode":"backward"},"expectations":{}}`, "invalid_value", "schema.fields[0].type.scale"},
		{"delimiter on json", `{"apiVersion":"sandman.contracts/v1","kind":"DatasetContract","name":"x","format":{"type":"json","delimiter":"|"},"schema":{"fields":[{"name":"a","type":"string"}]},"compatibility":{"mode":"backward"},"expectations":{}}`, "invalid_value", "format.delimiter"},
		{"bad duration", strings.Replace(validCSVContract, `"recordCount": {"min": 1, "max": 10},`, `"recordCount": {"min": 1, "max": 10}, "freshness": {"field":"id","maxAge":"-5s"},`, 1), "invalid_value", "expectations.freshness.maxAge"},
		{"undeclared primary key", strings.Replace(validCSVContract, `"primaryKey": ["id"]`, `"primaryKey": ["missing"]`, 1), "invalid_value", "schema.primaryKey[0]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rep := Parse(tc.name, []byte(tc.doc))
			if rep.Valid {
				t.Fatalf("invalid contract accepted: %+v", rep)
			}
			found := false
			for _, d := range rep.Diagnostics {
				if d.Code == tc.code && (tc.path == "" || strings.HasPrefix(d.Path, tc.path)) {
					found = true
				}
			}
			if !found {
				t.Fatalf("diagnostics %+v missing %s at %s", rep.Diagnostics, tc.code, tc.path)
			}
		})
	}
}

func TestStoreApplyVersionsRefsAndPathGlobs(t *testing.T) {
	if got, err := ValidatePathGlob("/"); err != nil || got != "/*" {
		t.Fatalf("ValidatePathGlob(/) = %q, %v", got, err)
	}
	if got, err := ValidatePathGlob("/*.parquet"); err != nil || got != "*.parquet" {
		t.Fatalf("ValidatePathGlob(/*.parquet) = %q, %v", got, err)
	}
	for _, bad := range []string{"", "../x", "/a/../b", "a//b"} {
		if _, err := ValidatePathGlob(bad); err == nil {
			t.Fatalf("ValidatePathGlob(%q) accepted unsafe glob", bad)
		}
	}
	if !MatchPathGlob("*.parquet", "a.parquet") || MatchPathGlob("*.parquet", "nested/a.parquet") {
		t.Fatal("root glob must not silently match nested paths")
	}
	if !MatchPathGlob("/*", "nested/a.parquet") {
		t.Fatal("whole-view glob must match nested paths")
	}

	store := NewStore(t.TempDir())
	doc, rep := Parse("orders.json", []byte(validCSVContract))
	if !rep.Valid {
		t.Fatalf("parse: %+v", rep.Diagnostics)
	}
	rec1, replay, err := store.Apply(doc, []byte(validCSVContract), rep.Hash)
	if err != nil || replay || rec1.Version != 1 {
		t.Fatalf("apply v1 = %+v replay=%t err=%v", rec1, replay, err)
	}
	// Idempotent apply of equivalent content.
	recAgain, replay, err := store.Apply(doc, []byte(validCSVContract), rep.Hash)
	if err != nil || !replay || recAgain.Version != 1 || recAgain.Hash != rec1.Hash {
		t.Fatalf("idempotent apply = %+v replay=%t err=%v", recAgain, replay, err)
	}
	// Changed document -> version 2, version 1 immutable.
	v2Doc := strings.Replace(validCSVContract, `"description": "orders dataset"`, `"description": "orders dataset v2"`, 1)
	doc2, rep2 := Parse("orders.json", []byte(v2Doc))
	if !rep2.Valid || rep2.Hash == rep.Hash {
		t.Fatalf("parse v2: %+v", rep2)
	}
	rec2, replay, err := store.Apply(doc2, []byte(v2Doc), rep2.Hash)
	if err != nil || replay || rec2.Version != 2 {
		t.Fatalf("apply v2 = %+v replay=%t err=%v", rec2, replay, err)
	}
	for _, ref := range []string{"orders", "orders@1", "orders@2", "orders@" + rep.Hash} {
		got, err := store.Resolve(ref)
		if err != nil {
			t.Fatalf("resolve %s: %v", ref, err)
		}
		wantVersion := 2
		if ref == "orders@1" || strings.HasSuffix(ref, rep.Hash) {
			wantVersion = 1
		}
		if got.Version != wantVersion {
			t.Fatalf("resolve %s = v%d, want v%d", ref, got.Version, wantVersion)
		}
	}
	if _, err := store.Resolve("orders@9"); err == nil {
		t.Fatal("missing version resolved")
	}
	versions, err := store.Versions("orders")
	if err != nil || len(versions) != 2 || versions[0].Version != 1 || versions[1].Version != 2 {
		t.Fatalf("versions = %+v err=%v", versions, err)
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].Version != 2 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
}

func TestStoreBindingsExclusivityAndEvalIdempotency(t *testing.T) {
	store := NewStore(t.TempDir())
	doc, rep := Parse("orders.json", []byte(validCSVContract))
	rec, _, err := store.Apply(doc, []byte(validCSVContract), rep.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Apply(doc, []byte(validCSVContract), rep.Hash); err != nil {
		t.Fatal(err)
	}
	b1, err := store.PutBinding(client.ContractBinding{
		ID: "b1", Contract: "orders", Selector: client.ContractSelector{Repo: "orders", PathGlob: "/*.csv"},
	})
	if err != nil {
		t.Fatalf("put binding: %v", err)
	}
	if b1.Resolved == nil || b1.Resolved.Version != rec.Version || b1.Contract != "orders@1" || b1.Enforcement != "enforce" {
		t.Fatalf("normalized binding = %+v", b1)
	}
	// Same selector with another id conflicts (409).
	_, err = store.PutBinding(client.ContractBinding{
		ID: "b2", Contract: "orders", Selector: client.ContractSelector{Repo: "orders", PathGlob: "/"},
	})
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != "contract_binding_conflict" || ce.HTTPStatus() != 409 {
		t.Fatalf("conflict error = %v", err)
	}
	// Overlapping whole-view glob for same repo/branch also conflicts.
	_, err = store.PutBinding(client.ContractBinding{
		ID: "b3", Contract: "orders", Selector: client.ContractSelector{Repo: "orders", PathGlob: "/"},
	})
	if !errors.As(err, &ce) || ce.Code != "contract_binding_conflict" {
		t.Fatalf("overlap conflict error = %v", err)
	}
	// Disjoint nested glob is allowed; root-only glob does not overlap it.
	if _, err := store.PutBinding(client.ContractBinding{
		ID: "b4", Contract: "orders", Selector: client.ContractSelector{Repo: "orders", PathGlob: "nested/*.csv"},
	}); err != nil {
		t.Fatalf("disjoint nested binding rejected: %v", err)
	}
	if _, err := store.PutBinding(client.ContractBinding{
		ID: "b5", Contract: "orders", Selector: client.ContractSelector{Repo: "orders2", PathGlob: "/*.csv"},
	}); err != nil {
		t.Fatalf("other-repo binding rejected: %v", err)
	}
	if err := store.DeleteBinding("b1"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBinding("b1"); err == nil {
		t.Fatal("double delete succeeded")
	}

	// Save evaluation is immutable/idempotent by evaluationKey.
	key := strings.Repeat("a", 64)
	ev := client.ContractEvaluationRecord{
		EvaluationKey: key,
		Contract:      client.ContractRef{Name: rec.Name, Version: rec.Version, Hash: rec.Hash},
		Revision:      client.DatasetRevisionRef{Repo: "orders", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"},
		PathGlob:      "/*", Outcome: "pass",
		Report: client.ContractReport{SchemaVersion: 1, Outcome: "pass"},
	}
	saved, replay, err := store.SaveEvaluation(ev)
	if err != nil || replay || saved.EvaluatedAt == "" {
		t.Fatalf("save evaluation = %+v replay=%t err=%v", saved, replay, err)
	}
	ev.Outcome = "fail"
	saved2, replay, err := store.SaveEvaluation(ev)
	if err != nil || !replay || saved2.Outcome != "pass" {
		t.Fatalf("idempotent evaluation = %+v replay=%t err=%v", saved2, replay, err)
	}
	if got, err := store.LoadEvaluation(key); err != nil || got.Outcome != "pass" {
		t.Fatalf("load evaluation = %+v err=%v", got, err)
	}
}

func fileSource(path, content string) FileSource {
	return FileSource{Path: path, Size: int64(len(content)), Read: func() ([]byte, error) { return []byte(content), nil }}
}

func TestEvaluateCSVConformanceAndExpectations(t *testing.T) {
	doc, rep := Parse("orders.json", []byte(validCSVContract))
	if !rep.Valid {
		t.Fatalf("parse: %+v", rep.Diagnostics)
	}
	ref := client.ContractRef{Name: doc.Name, Version: 1, Hash: rep.Hash}
	rev := client.DatasetRevisionRef{Repo: "orders", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	input := Input{
		Contract: doc, ContractRef: ref, Revision: rev, PathGlob: "/*.csv",
		EvaluationTime: at,
		Files: []FileSource{
			fileSource("data.csv", "id,name,score\n1,alpha,1.5\n2,beta,\n"),
			fileSource("nested/ignored.csv", "junk"),
		},
	}
	report := Evaluate(input)
	if report.Outcome != "pass" || !report.Complete || report.Truncated {
		t.Fatalf("expected pass report: %+v", report)
	}
	if len(report.Checks) != 5 {
		t.Fatalf("checks = %+v", report.Checks)
	}
	if report.Profile == nil || report.Profile.Records != 2 || report.Profile.Files != 1 {
		t.Fatalf("profile = %+v", report.Profile)
	}
	byKind := map[string]client.ContractCheckResult{}
	for _, c := range report.Checks {
		byKind[c.Kind] = c
	}
	if byKind["format"].Status != "passed" || byKind["schema"].Status != "passed" ||
		byKind["compatibility"].Status != "passed" || byKind["expectations"].Status != "passed" ||
		byKind["drift"].Status != "skipped" {
		t.Fatalf("check statuses = %+v", report.Checks)
	}
	if report.EvaluationKey == "" || len(report.EvaluationKey) != 64 {
		t.Fatalf("evaluationKey = %q", report.EvaluationKey)
	}
	// Same deterministic input yields the same evaluation key.
	report2 := Evaluate(input)
	if report2.EvaluationKey != report.EvaluationKey {
		t.Fatalf("evaluation key is not deterministic: %s vs %s", report.EvaluationKey, report2.EvaluationKey)
	}

	// Violations: missing required field, unexpected extra, type mismatch,
	// null violation, duplicate primary key, record count exceeded.
	bad := Evaluate(Input{
		Contract: doc, ContractRef: ref, Revision: rev, PathGlob: "/*.csv", EvaluationTime: at,
		Files: []FileSource{
			fileSource("bad.csv",
				"id,name,extra\nnotint,,y\n,x,y\n1,a,y\n1,b,y\n1,c,y\n1,d,y\n1,e,y\n1,f,y\n1,g,y\n1,h,y\n"),
			fileSource("missing.csv", "name,score\nalpha,1\n"),
		},
	})
	if bad.Outcome != "fail" {
		t.Fatalf("expected fail outcome: %+v", bad)
	}
	codes := map[string]bool{}
	for _, f := range bad.Findings {
		codes[f.Code] = true
	}
	for _, want := range []string{"schema_missing_field", "schema_unexpected_field", "schema_type_mismatch", "schema_null_violation", "schema_key_violation", "expectation_failed"} {
		if !codes[want] {
			t.Fatalf("missing finding %s in %+v", want, bad.Findings)
		}
	}
	if !bad.Complete || bad.Truncated {
		t.Fatalf("complete evidence expected for deterministic schema failures: complete=%t truncated=%t gaps=%+v", bad.Complete, bad.Truncated, bad.Gaps)
	}
}

func TestEvaluateCompatibilityModesAndBaseline(t *testing.T) {
	baseDoc, baseRep := Parse("orders.json", []byte(validCSVContract))
	if !baseRep.Valid {
		t.Fatalf("parse base: %+v", baseRep.Diagnostics)
	}
	baseRef := &client.ContractRef{Name: baseDoc.Name, Version: 1, Hash: baseRep.Hash}
	rev := client.DatasetRevisionRef{Repo: "orders", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"}
	files := []FileSource{fileSource("data.csv", "id,name,score,note\n1,alpha,1.5,ok\n")}
	baseInput := func(doc *client.DatasetContract, ref client.ContractRef) Input {
		return Input{
			Contract: doc, ContractRef: ref, Revision: rev, PathGlob: "/*.csv",
			Files: files, BaselineContract: baseDoc, BaselineContractRef: baseRef,
		}
	}
	// Adding a required field is breaking under backward compatibility.
	addedRequired, rep := Parse("orders.json", []byte(strings.Replace(validCSVContract,
		`{"name": "score", "type": "float64", "required": false, "nullable": true}`,
		`{"name": "score", "type": "float64", "required": false, "nullable": true}, {"name": "note", "type": "string"}`, 1)))
	if !rep.Valid {
		t.Fatalf("parse added: %+v", rep.Diagnostics)
	}
	r := Evaluate(baseInput(addedRequired, client.ContractRef{Name: docName(addedRequired), Version: 2, Hash: rep.Hash}))
	hit := false
	for _, f := range r.Findings {
		if f.Kind == "compatibility" && f.Code == "compatibility_breaking" {
			hit = true
		}
	}
	if !hit || r.Outcome != "fail" {
		t.Fatalf("required add should be breaking: outcome=%s findings=%+v", r.Outcome, r.Findings)
	}
	// Explicit rule override allows the required addition.
	overrideDoc := addedRequired
	overrideDoc.Compatibility.Rules = &client.ContractCompatibilityRules{AllowAddRequiredField: new(true)}
	overrideDoc.Compatibility.Baseline = "orders@1"
	if r := Evaluate(baseInput(overrideDoc, client.ContractRef{Name: docName(overrideDoc), Version: 2, Hash: rep.Hash})); r.Outcome != "pass" {
		t.Fatalf("override should pass compatibility: outcome=%s findings=%+v", r.Outcome, r.Findings)
	}
	// Reordering positional CSV fields is breaking under backward.
	reordered, rep := Parse("orders.json", []byte(strings.Replace(validCSVContract,
		`{"name": "id", "type": "int64"},
      {"name": "name", "type": "string"}`, `{"name": "name", "type": "string"},
      {"name": "id", "type": "int64"}`, 1)))
	if !rep.Valid {
		t.Fatalf("parse reordered: %+v", rep.Diagnostics)
	}
	if r := Evaluate(baseInput(reordered, client.ContractRef{Name: "orders", Version: 2, Hash: rep.Hash})); r.Outcome != "fail" {
		t.Fatalf("csv reorder should fail compatibility: %+v", r.Findings)
	}
	// Explicit missing baseline is unavailable and recorded as a gap.
	missingBase := *baseDoc
	missingBase.Compatibility.Baseline = "orders@99"
	if r := Evaluate(Input{
		Contract: &missingBase, ContractRef: client.ContractRef{Name: "orders", Version: 2, Hash: rep.Hash},
		Revision: rev, PathGlob: "/*.csv", Files: files,
		BaselineContractExplicit: true,
	}); r.Outcome == "pass" {
		t.Fatalf("missing explicit baseline should not pass: %+v", r)
	}
}

func docName(d *client.DatasetContract) string { return d.Name }

func TestEvaluateDriftAndBindingResolutionData(t *testing.T) {
	doc, rep := Parse("orders.json", []byte(validCSVContract))
	if !rep.Valid {
		t.Fatalf("parse: %+v", rep.Diagnostics)
	}
	drift := true
	doc.Expectations.Drift = &client.ContractDriftPolicy{
		Enabled:  &drift,
		Baseline: "previous-revision",
		Schema:   &client.ContractDriftSchemaPolicy{},
		Distribution: &client.ContractDriftDistributionPolicy{
			MaxNullRatioDelta: new(0.1),
			CategoricalFields: []string{"name"},
			NumericFields:     []string{"score"},
		},
	}
	// Re-parse after mutation so the document model matches the hash input
	// for the test's realistic baseline data.
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	doc, rep = Parse("orders.json", raw)
	if !rep.Valid {
		t.Fatalf("reparse drift doc: %+v", rep.Diagnostics)
	}
	baseRev := client.DatasetRevisionRef{Repo: "orders", Ref: "c000000000000000", Kind: "commit", Commit: "c000000000000000", Branch: "master"}
	rev := client.DatasetRevisionRef{Repo: "orders", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"}
	// Baseline has id,name,score; current adds extra column `region` and
	// changes null ratio/distribution.
	baseline := []FileSource{fileSource("data.csv", "id,name,score\n1,a,1\n2,b,2\n")}
	current := []FileSource{fileSource("data.csv", "id,name,score,region\n1,z,9.5,x\n2,z,9.6,x\n")}
	r := Evaluate(Input{
		Contract: doc, ContractRef: client.ContractRef{Name: doc.Name, Version: 2, Hash: rep.Hash},
		Revision: rev, PathGlob: "/*.csv", Files: current,
		BaselineRevision: &BaselineRevision{Revision: baseRev, Files: baseline},
	})
	codes := map[string]bool{}
	for _, f := range r.Findings {
		codes[f.Code] = true
	}
	if !codes["drift_schema_added_field"] {
		t.Fatalf("missing drift schema added field finding: %+v", r.Findings)
	}
	if len(r.Metrics) == 0 {
		t.Fatalf("expected drift metrics: %+v", r)
	}
	if r.Baseline == nil || r.Baseline.Kind != "revision" || r.Baseline.Revision == nil || r.Baseline.Revision.Commit != baseRev.Commit {
		t.Fatalf("baseline = %+v", r.Baseline)
	}
	// Missing baseline is an explicit gap/warning, never a fabricated pass.
	r2 := Evaluate(Input{
		Contract: doc, ContractRef: client.ContractRef{Name: doc.Name, Version: 2, Hash: rep.Hash},
		Revision: rev, PathGlob: "/*.csv", Files: current,
	})
	if r2.Outcome == "pass" || r2.Complete {
		t.Fatalf("missing baseline should not be complete pass: %+v", r2)
	}
	foundGap := false
	for _, g := range r2.Gaps {
		if g.Code == "baseline_unavailable" {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("missing baseline gap absent: %+v", r2.Gaps)
	}
}
