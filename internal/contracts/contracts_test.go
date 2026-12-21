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

const compatBaseContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders",
  "format": {"type": "text"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string", "required": false},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "parent_id", "type": "int64", "required": false, "nullable": true}
    ],
    "primaryKey": ["id"],
    "uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {}
}`

func mustContract(t *testing.T, raw string) *client.DatasetContract {
	t.Helper()
	doc, rep := Parse("orders.json", []byte(raw))
	if !rep.Valid {
		t.Fatalf("parse contract: %+v", rep.Diagnostics)
	}
	return doc
}

func cloneContract(t *testing.T, doc *client.DatasetContract) *client.DatasetContract {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var cp client.DatasetContract
	if err := json.Unmarshal(b, &cp); err != nil {
		t.Fatal(err)
	}
	return &cp
}

func contractField(doc *client.DatasetContract, name string) *client.ContractField {
	for i := range doc.Schema.Fields {
		if doc.Schema.Fields[i].Name == name {
			return &doc.Schema.Fields[i]
		}
	}
	return nil
}

func compatibilityFindings(r client.ContractReport) []client.ContractFinding {
	var out []client.ContractFinding
	for _, f := range r.Findings {
		if f.Kind == "compatibility" {
			out = append(out, f)
		}
	}
	return out
}

func compatibilityStatus(r client.ContractReport) string {
	for _, c := range r.Checks {
		if c.Kind == "compatibility" {
			return c.Status
		}
	}
	return ""
}

func evaluateCompatibilityPair(t *testing.T, base, cur *client.DatasetContract) client.ContractReport {
	t.Helper()
	rev := client.DatasetRevisionRef{Repo: "orders", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"}
	baseHash := strings.Repeat("a", 64)
	return Evaluate(Input{
		Contract: cur, ContractRef: client.ContractRef{Name: "orders", Version: 2, Hash: strings.Repeat("b", 64)},
		Revision: rev, PathGlob: "/*.txt",
		Files:                    []FileSource{fileSource("data.txt", "sample")},
		BaselineContract:         base,
		BaselineContractRef:      &client.ContractRef{Name: "orders", Version: 1, Hash: baseHash},
		BaselineContractExplicit: true,
	})
}

func TestParseSchemaUniqueAndForeignKeyValidation(t *testing.T) {
	valid := mustContract(t, compatBaseContractJSON)
	if len(valid.Schema.UniqueKeys) != 1 || valid.Schema.UniqueKeys[0].Name != "name_uk" {
		t.Fatalf("uniqueKeys parsed = %+v", valid.Schema.UniqueKeys)
	}
	withFK := strings.Replace(compatBaseContractJSON,
		`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]`,
		`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}], "foreignKeys": [{"name": "parent_fk", "fields": ["parent_id"], "references": ["id"]}]`, 1)
	fkDoc := mustContract(t, withFK)
	if len(fkDoc.Schema.ForeignKeys) != 1 || fkDoc.Schema.ForeignKeys[0].Name != "parent_fk" {
		t.Fatalf("foreignKeys parsed = %+v", fkDoc.Schema.ForeignKeys)
	}

	cases := []struct {
		name string
		raw  string
		code string
		path string
		msg  string
	}{
		{
			name: "unique key undeclared field",
			raw: strings.Replace(compatBaseContractJSON,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]`,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["missing"]}]`, 1),
			code: "invalid_value", path: "schema.uniqueKeys[0].fields[0]", msg: "undeclared field",
		},
		{
			name: "unique key duplicate field",
			raw: strings.Replace(compatBaseContractJSON,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]`,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name", "name"]}]`, 1),
			code: "duplicate_name", path: "schema.uniqueKeys[0].fields[1]", msg: "duplicate item",
		},
		{
			name: "foreign key undeclared local field",
			raw: strings.Replace(compatBaseContractJSON,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]`,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}], "foreignKeys": [{"name": "fk", "fields": ["missing"], "references": ["id"]}]`, 1),
			code: "invalid_value", path: "schema.foreignKeys[0].fields[0]", msg: "undeclared field",
		},
		{
			name: "foreign key arity mismatch",
			raw: strings.Replace(compatBaseContractJSON,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]`,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}], "foreignKeys": [{"name": "fk", "fields": ["parent_id"], "references": ["id", "name"]}]`, 1),
			code: "invalid_value", path: "schema.foreignKeys[0].references", msg: "must match",
		},
		{
			name: "foreign key incompatible type",
			raw: strings.Replace(compatBaseContractJSON,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]`,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}], "foreignKeys": [{"name": "fk", "fields": ["parent_id"], "references": ["name"]}]`, 1),
			code: "invalid_value", path: "schema.foreignKeys[0].references", msg: "not compatible",
		},
		{
			name: "foreign key non-unique target",
			raw: strings.Replace(compatBaseContractJSON,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]`,
				`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}], "foreignKeys": [{"name": "fk", "fields": ["score"], "references": ["parent_id"]}]`, 1),
			code: "invalid_value", path: "schema.foreignKeys[0].references", msg: "must form",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, rep := Parse("bad.json", []byte(tc.raw))
			if rep.Valid {
				t.Fatalf("invalid contract accepted: %+v", rep)
			}
			_ = doc
			found := false
			for _, d := range rep.Diagnostics {
				if d.Code == tc.code && d.Path == tc.path && strings.Contains(d.Message, tc.msg) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("missing diagnostic code=%s path=%s msg~%q in %+v", tc.code, tc.path, tc.msg, rep.Diagnostics)
			}
		})
	}

	// A foreign key to a field with constraints.unique=true is accepted.
	uniqueFieldFK := strings.Replace(compatBaseContractJSON,
		`{"name": "name", "type": "string", "required": false}`,
		`{"name": "name", "type": "string", "required": false, "constraints": {"unique": true}}`, 1)
	uniqueFieldFK = strings.Replace(uniqueFieldFK,
		`"uniqueKeys": [{"name": "name_uk", "fields": ["name"]}]`,
		`"foreignKeys": [{"name": "fk", "fields": ["parent_id"], "references": ["name"]}]`, 1)
	uniqueFieldFK = strings.Replace(uniqueFieldFK,
		`{"name": "parent_id", "type": "int64", "required": false, "nullable": true}`,
		`{"name": "parent_id", "type": "string", "required": false, "nullable": true}`, 1)
	mustContract(t, uniqueFieldFK)
}

func TestEvaluateUniqueKeyAndReferentialIntegrityChecks(t *testing.T) {
	raw := `{
	  "apiVersion": "sandman.contracts/v1",
	  "kind": "DatasetContract",
	  "name": "items",
	  "format": {"type": "csv"},
	  "schema": {
	    "fields": [
	      {"name": "id", "type": "int64"},
	      {"name": "parent_id", "type": "int64", "required": false, "nullable": true},
	      {"name": "code", "type": "string"},
	      {"name": "region", "type": "string"}
	    ],
	    "primaryKey": ["id"],
	    "uniqueKeys": [{"name": "code_region", "fields": ["code", "region"]}],
	    "foreignKeys": [{"name": "parent", "fields": ["parent_id"], "references": ["id"]}]
	  },
	  "compatibility": {"mode": "backward"},
	  "expectations": {"recordCount": {"min": 1}}
	}`
	doc := mustContract(t, raw)
	doc.Compatibility.Mode = "none"
	rev := client.DatasetRevisionRef{Repo: "items", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"}
	eval := func(csv string) client.ContractReport {
		return Evaluate(Input{
			Contract: doc, ContractRef: client.ContractRef{Name: doc.Name, Version: 1, Hash: strings.Repeat("a", 64)},
			Revision: rev, PathGlob: "/*.csv",
			Files: []FileSource{fileSource("items.csv", csv)},
		})
	}

	// Duplicate composite key and dangling foreign key are rejected.
	bad := eval("id,parent_id,code,region\n1,,A,x\n2,1,A,x\n3,99,B,y\n")
	if bad.Outcome != "fail" {
		t.Fatalf("expected fail outcome: %+v", bad)
	}
	codes := map[string][]client.ContractFinding{}
	for _, f := range bad.Findings {
		codes[f.Code] = append(codes[f.Code], f)
	}
	uk := codes["schema_key_violation"]
	if len(uk) == 0 {
		t.Fatalf("missing unique key violation: %+v", bad.Findings)
	}
	ukHit := false
	for _, f := range uk {
		if f.Subject == "code_region" && f.Field == "code,region" && strings.Contains(f.Message, "unique key code_region") && strings.Contains(f.Message, "code,region") {
			ukHit = true
		}
	}
	if !ukHit {
		t.Fatalf("unique key diagnostic missing details: %+v", uk)
	}
	fk := codes["schema_reference_violation"]
	if len(fk) == 0 {
		t.Fatalf("missing referential integrity finding: %+v", bad.Findings)
	}
	if fk[0].Subject != "parent" || fk[0].Field != "parent_id" ||
		!strings.Contains(fk[0].Message, "foreign key parent") || !strings.Contains(fk[0].Message, "[99]") {
		t.Fatalf("foreign key diagnostic = %+v", fk[0])
	}

	// Unique tuples, parent rows before/after children, and null keys pass.
	good := eval("id,parent_id,code,region\n1,,A,x\n2,1,A,y\n3,2,B,x\n")
	if good.Outcome != "pass" {
		t.Fatalf("valid data rejected: outcome=%s findings=%+v", good.Outcome, good.Findings)
	}
}

func TestEvaluateCompatibilityAllowedAndRejectedSchemaChanges(t *testing.T) {
	base := mustContract(t, compatBaseContractJSON)
	expectRejected := func(t *testing.T, cur *client.DatasetContract, wantMsg string) client.ContractFinding {
		t.Helper()
		r := evaluateCompatibilityPair(t, base, cur)
		if r.Outcome != "fail" || compatibilityStatus(r) != "failed" {
			t.Fatalf("expected compatibility failure: outcome=%s status=%s findings=%+v", r.Outcome, compatibilityStatus(r), r.Findings)
		}
		fs := compatibilityFindings(r)
		if len(fs) == 0 {
			t.Fatal("expected compatibility findings")
		}
		for _, f := range fs {
			if f.Code == "compatibility_breaking" && strings.Contains(f.Message, wantMsg) {
				return f
			}
		}
		t.Fatalf("no compatibility finding containing %q in %+v", wantMsg, fs)
		return client.ContractFinding{}
	}
	expectAllowed := func(t *testing.T, cur *client.DatasetContract) {
		t.Helper()
		r := evaluateCompatibilityPair(t, base, cur)
		if r.Outcome != "pass" || compatibilityStatus(r) != "passed" {
			t.Fatalf("expected compatibility pass: outcome=%s status=%s findings=%+v", r.Outcome, compatibilityStatus(r), r.Findings)
		}
		if fs := compatibilityFindings(r); len(fs) != 0 {
			t.Fatalf("unexpected compatibility findings: %+v", fs)
		}
	}

	t.Run("backward add optional allowed", func(t *testing.T) {
		cur := cloneContract(t, base)
		opt := false
		cur.Schema.Fields = append(cur.Schema.Fields, client.ContractField{Name: "note", Type: client.ContractFieldType{Type: "string"}, Required: &opt})
		expectAllowed(t, cur)
	})
	t.Run("backward add required rejected", func(t *testing.T) {
		cur := cloneContract(t, base)
		cur.Schema.Fields = append(cur.Schema.Fields, client.ContractField{Name: "note", Type: client.ContractFieldType{Type: "string"}})
		expectRejected(t, cur, `field "note" was added and is not allowed by backward compatibility`)
	})
	t.Run("backward remove optional rejected", func(t *testing.T) {
		cur := cloneContract(t, base)
		cur.Schema.Fields = removeFieldByName(cur.Schema.Fields, "name")
		cur.Schema.UniqueKeys = nil
		expectRejected(t, cur, `field "name" was removed`)
	})
	t.Run("forward remove optional allowed", func(t *testing.T) {
		finalBase := cloneContract(t, base)
		finalBase.Compatibility.Mode = "forward"
		finalBase.Schema.UniqueKeys = nil
		cur := cloneContract(t, finalBase)
		cur.Schema.Fields = removeFieldByName(cur.Schema.Fields, "name")
		r := evaluateCompatibilityPair(t, finalBase, cur)
		if r.Outcome != "pass" {
			t.Fatalf("forward optional removal should be allowed: %+v", r.Findings)
		}
	})
	t.Run("forward remove required rejected", func(t *testing.T) {
		finalBase := cloneContract(t, base)
		finalBase.Compatibility.Mode = "forward"
		cur := cloneContract(t, finalBase)
		cur.Schema.Fields = removeFieldByName(cur.Schema.Fields, "id")
		cur.Schema.PrimaryKey = nil
		r := evaluateCompatibilityPair(t, finalBase, cur)
		if r.Outcome != "fail" {
			t.Fatalf("forward required removal should be rejected: %+v", r.Findings)
		}
		hit := false
		for _, f := range compatibilityFindings(r) {
			if strings.Contains(f.Message, `field "id" was removed`) && strings.Contains(f.Message, "required field removal is breaking") {
				hit = true
			}
		}
		if !hit {
			t.Fatalf("missing required removal diagnostic: %+v", compatibilityFindings(r))
		}
	})
	t.Run("forward add optional rejected", func(t *testing.T) {
		finalBase := cloneContract(t, base)
		finalBase.Compatibility.Mode = "forward"
		cur := cloneContract(t, finalBase)
		opt := false
		cur.Schema.Fields = append(cur.Schema.Fields, client.ContractField{Name: "note", Type: client.ContractFieldType{Type: "string"}, Required: &opt})
		r := evaluateCompatibilityPair(t, finalBase, cur)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "was added and is not allowed by forward compatibility") {
			t.Fatalf("forward field addition should be rejected: %+v", r.Findings)
		}
	})
	t.Run("backward type widen allowed", func(t *testing.T) {
		wb := cloneContract(t, base)
		contractField(wb, "score").Type = client.ContractFieldType{Type: "int32"}
		cur := cloneContract(t, wb)
		contractField(cur, "score").Type = client.ContractFieldType{Type: "int64"}
		r := evaluateCompatibilityPair(t, wb, cur)
		if r.Outcome != "pass" {
			t.Fatalf("widening int32->int64 should be allowed: %+v", r.Findings)
		}
	})
	t.Run("backward type narrow rejected", func(t *testing.T) {
		cur := cloneContract(t, base)
		contractField(cur, "score").Type = client.ContractFieldType{Type: "int64"}
		wb := cloneContract(t, base)
		contractField(wb, "score").Type = client.ContractFieldType{Type: "int64"}
		cur = cloneContract(t, wb)
		contractField(cur, "score").Type = client.ContractFieldType{Type: "int32"}
		r := evaluateCompatibilityPair(t, wb, cur)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "type changed from int64 to int32") {
			t.Fatalf("narrowing should be rejected: %+v", r.Findings)
		}
	})
	t.Run("forward type narrow allowed", func(t *testing.T) {
		fwb := cloneContract(t, base)
		fwb.Compatibility.Mode = "forward"
		contractField(fwb, "score").Type = client.ContractFieldType{Type: "int64"}
		cur := cloneContract(t, fwb)
		contractField(cur, "score").Type = client.ContractFieldType{Type: "int32"}
		r := evaluateCompatibilityPair(t, fwb, cur)
		if r.Outcome != "pass" {
			t.Fatalf("forward narrow should be allowed: %+v", r.Findings)
		}
	})
	t.Run("kind change always rejected", func(t *testing.T) {
		for _, mode := range []string{"backward", "forward"} {
			b := cloneContract(t, base)
			b.Compatibility.Mode = mode
			cur := cloneContract(t, b)
			contractField(cur, "score").Type = client.ContractFieldType{Type: "string"}
			r := evaluateCompatibilityPair(t, b, cur)
			if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "type changed from float64 to string") {
				t.Fatalf("%s kind change should be rejected: %+v", mode, r.Findings)
			}
		}
	})
	t.Run("constraint relax allowed backward and rejected forward", func(t *testing.T) {
		b := cloneContract(t, base)
		minBase := 1.0
		contractField(b, "score").Constraints = &client.ContractConstraints{Minimum: &minBase}
		cur := cloneContract(t, b)
		minCur := 0.5
		contractField(cur, "score").Constraints = &client.ContractConstraints{Minimum: &minCur}
		if r := evaluateCompatibilityPair(t, b, cur); r.Outcome != "pass" {
			t.Fatalf("backward constraint relaxation should be allowed: %+v", r.Findings)
		}
		fb := cloneContract(t, b)
		fb.Compatibility.Mode = "forward"
		fcur := cloneContract(t, fb)
		minF := 0.5
		contractField(fcur, "score").Constraints = &client.ContractConstraints{Minimum: &minF}
		r := evaluateCompatibilityPair(t, fb, fcur)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "constraints were relaxed") {
			t.Fatalf("forward constraint relaxation should be rejected: %+v", r.Findings)
		}
	})
	t.Run("constraint tighten rejected backward and allowed forward", func(t *testing.T) {
		b := cloneContract(t, base)
		minBase := 1.0
		contractField(b, "score").Constraints = &client.ContractConstraints{Minimum: &minBase}
		cur := cloneContract(t, b)
		minCur := 2.0
		contractField(cur, "score").Constraints = &client.ContractConstraints{Minimum: &minCur}
		r := evaluateCompatibilityPair(t, b, cur)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "constraints were tightened") {
			t.Fatalf("backward constraint tightening should be rejected: %+v", r.Findings)
		}
		fb := cloneContract(t, b)
		fb.Compatibility.Mode = "forward"
		fcur := cloneContract(t, fb)
		minF := 2.0
		contractField(fcur, "score").Constraints = &client.ContractConstraints{Minimum: &minF}
		if r := evaluateCompatibilityPair(t, fb, fcur); r.Outcome != "pass" {
			t.Fatalf("forward constraint tightening should be allowed: %+v", r.Findings)
		}
	})
	t.Run("enum and pattern relaxation vs tightening", func(t *testing.T) {
		b := cloneContract(t, base)
		contractField(b, "score").Constraints = &client.ContractConstraints{Enum: []any{"a", "b"}, Pattern: "^a"}
		// Adding an enum value (superset) and removing the pattern are relaxations.
		cur := cloneContract(t, b)
		contractField(cur, "score").Constraints = &client.ContractConstraints{Enum: []any{"a", "b", "c"}}
		if r := evaluateCompatibilityPair(t, b, cur); r.Outcome != "pass" {
			t.Fatalf("backward relaxation should pass: %+v", r.Findings)
		}
		// Introducing a pattern on an unconstrained field tightens.
		plain := cloneContract(t, base)
		pat := cloneContract(t, plain)
		contractField(pat, "score").Constraints = &client.ContractConstraints{Pattern: "^a"}
		r := evaluateCompatibilityPair(t, plain, pat)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "constraints were tightened") {
			t.Fatalf("pattern addition should tighten: %+v", r.Findings)
		}
	})
	t.Run("forward enum tightening allowed and removal rejected", func(t *testing.T) {
		b := cloneContract(t, base)
		b.Compatibility.Mode = "forward"
		contractField(b, "score").Constraints = &client.ContractConstraints{Enum: []any{"a", "b"}}
		cur := cloneContract(t, b)
		contractField(cur, "score").Constraints = &client.ContractConstraints{Enum: []any{"a"}}
		if r := evaluateCompatibilityPair(t, b, cur); r.Outcome != "pass" {
			t.Fatalf("forward enum shrink should pass: %+v", r.Findings)
		}
		cur2 := cloneContract(t, b)
		contractField(cur2, "score").Constraints = &client.ContractConstraints{Enum: []any{"a", "b", "c"}}
		r := evaluateCompatibilityPair(t, b, cur2)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "constraints were relaxed") {
			t.Fatalf("forward enum growth should be rejected: %+v", r.Findings)
		}
	})
	t.Run("primary key add and remove compatibility", func(t *testing.T) {
		noPK := cloneContract(t, base)
		noPK.Schema.PrimaryKey = nil
		// backward: adding PK tightens -> rejected; forward allows.
		r := evaluateCompatibilityPair(t, noPK, base)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "primary key") {
			t.Fatalf("backward PK addition should be rejected: %+v", r.Findings)
		}
		fnoPK := cloneContract(t, noPK)
		fnoPK.Compatibility.Mode = "forward"
		fwithPK := cloneContract(t, fnoPK)
		fwithPK.Schema.PrimaryKey = []string{"id"}
		if r := evaluateCompatibilityPair(t, fnoPK, fwithPK); r.Outcome != "pass" {
			t.Fatalf("forward PK addition should be allowed: %+v", r.Findings)
		}
		// Removing PK relaxes: backward allows, forward rejects.
		if r := evaluateCompatibilityPair(t, base, noPK); r.Outcome != "pass" {
			t.Fatalf("backward PK removal should be allowed: %+v", r.Findings)
		}
		ffwdBase := cloneContract(t, base)
		ffwdBase.Compatibility.Mode = "forward"
		ffwdCur := cloneContract(t, ffwdBase)
		ffwdCur.Schema.PrimaryKey = nil
		if r := evaluateCompatibilityPair(t, ffwdBase, ffwdCur); r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "primary key") {
			t.Fatalf("forward PK removal should be rejected: %+v", r.Findings)
		}
	})
	t.Run("unique key changes compatibility", func(t *testing.T) {
		noUK := cloneContract(t, base)
		noUK.Schema.UniqueKeys = nil
		r := evaluateCompatibilityPair(t, noUK, base)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "unique key name_uk was added") {
			t.Fatalf("backward unique key addition should be rejected: %+v", r.Findings)
		}
		fbase := cloneContract(t, noUK)
		fbase.Compatibility.Mode = "forward"
		fcur := cloneContract(t, fbase)
		fcur.Schema.UniqueKeys = []client.ContractUniqueKey{{Name: "name_uk", Fields: []string{"name"}}}
		if r := evaluateCompatibilityPair(t, fbase, fcur); r.Outcome != "pass" {
			t.Fatalf("forward unique key addition should be allowed: %+v", r.Findings)
		}
		if r := evaluateCompatibilityPair(t, base, noUK); r.Outcome != "pass" {
			t.Fatalf("backward unique key removal should be allowed: %+v", r.Findings)
		}
	})
	t.Run("foreign key changes compatibility", func(t *testing.T) {
		noFK := cloneContract(t, base)
		withFK := cloneContract(t, base)
		withFK.Schema.ForeignKeys = []client.ContractForeignKey{{Name: "parent_fk", Fields: []string{"parent_id"}, References: []string{"id"}}}
		r := evaluateCompatibilityPair(t, noFK, withFK)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "foreign key parent_fk was added") {
			t.Fatalf("backward FK addition should be rejected: %+v", r.Findings)
		}
		fbase := cloneContract(t, noFK)
		fbase.Compatibility.Mode = "forward"
		fcur := cloneContract(t, fbase)
		fcur.Schema.ForeignKeys = []client.ContractForeignKey{{Name: "parent_fk", Fields: []string{"parent_id"}, References: []string{"id"}}}
		if r := evaluateCompatibilityPair(t, fbase, fcur); r.Outcome != "pass" {
			t.Fatalf("forward FK addition should be allowed: %+v", r.Findings)
		}
		ffbase := cloneContract(t, withFK)
		ffbase.Compatibility.Mode = "forward"
		ffcur := cloneContract(t, ffbase)
		ffcur.Schema.ForeignKeys = nil
		r = evaluateCompatibilityPair(t, ffbase, ffcur)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), "foreign key parent_fk was removed") {
			t.Fatalf("forward FK removal should be rejected: %+v", r.Findings)
		}
	})
	t.Run("onViolation warn downgrades", func(t *testing.T) {
		cur := cloneContract(t, base)
		cur.Schema.Fields = append(cur.Schema.Fields, client.ContractField{Name: "note", Type: client.ContractFieldType{Type: "string"}})
		cur.Compatibility.OnViolation = "warn"
		r := evaluateCompatibilityPair(t, base, cur)
		if r.Outcome != "warn" || compatibilityStatus(r) != "warning" {
			t.Fatalf("onViolation=warn should warn: outcome=%s status=%s findings=%+v", r.Outcome, compatibilityStatus(r), r.Findings)
		}
		fs := compatibilityFindings(r)
		if len(fs) == 0 || fs[0].Severity != "warning" {
			t.Fatalf("expected warning compatibility findings: %+v", fs)
		}
	})
	t.Run("mode none skips compatibility", func(t *testing.T) {
		cur := cloneContract(t, base)
		cur.Compatibility.Mode = "none"
		cur.Schema.Fields = append(cur.Schema.Fields, client.ContractField{Name: "note", Type: client.ContractFieldType{Type: "string"}})
		r := evaluateCompatibilityPair(t, base, cur)
		if compatibilityStatus(r) != "skipped" || len(compatibilityFindings(r)) != 0 {
			t.Fatalf("mode none should skip: status=%s findings=%+v", compatibilityStatus(r), r.Findings)
		}
	})
	t.Run("full mode requires both directions and allows reorder", func(t *testing.T) {
		fb := cloneContract(t, base)
		fb.Compatibility.Mode = "full"
		reordered := cloneContract(t, fb)
		reordered.Schema.Fields[0], reordered.Schema.Fields[1] = reordered.Schema.Fields[1], reordered.Schema.Fields[0]
		if r := evaluateCompatibilityPair(t, fb, reordered); r.Outcome != "pass" {
			t.Fatalf("full mode non-positional reorder should pass: %+v", r.Findings)
		}
		opt := false
		added := cloneContract(t, fb)
		added.Schema.Fields = append(added.Schema.Fields, client.ContractField{Name: "note", Type: client.ContractFieldType{Type: "string"}, Required: &opt})
		if r := evaluateCompatibilityPair(t, fb, added); r.Outcome != "fail" {
			t.Fatalf("full mode optional addition should fail: %+v", r.Findings)
		}
		removed := cloneContract(t, fb)
		removed.Schema.Fields = removeFieldByName(removed.Schema.Fields, "name")
		removed.Schema.UniqueKeys = nil
		if r := evaluateCompatibilityPair(t, fb, removed); r.Outcome != "fail" {
			t.Fatalf("full mode optional removal should fail: %+v", r.Findings)
		}
	})
	t.Run("nullability transitions honor mode", func(t *testing.T) {
		nullableTrue := true
		nb := cloneContract(t, base)
		contractField(nb, "name").Required = nil
		contractField(nb, "name").Nullable = nil
		nn := cloneContract(t, nb)
		contractField(nn, "name").Required = &nullableTrue
		contractField(nn, "name").Nullable = &nullableTrue
		// Backward permits required->nullable relaxation.
		if r := evaluateCompatibilityPair(t, nb, nn); r.Outcome != "pass" {
			t.Fatalf("backward required->nullable should pass: %+v", r.Findings)
		}
		// Forward permits nullable/optional -> required tightening.
		fnb := cloneContract(t, nb)
		fnb.Compatibility.Mode = "forward"
		contractField(fnb, "name").Nullable = &nullableTrue
		fnn := cloneContract(t, fnb)
		contractField(fnn, "name").Required = &nullableTrue
		if r := evaluateCompatibilityPair(t, fnb, fnn); r.Outcome != "pass" {
			t.Fatalf("forward nullable->required should pass: %+v", r.Findings)
		}
		// Backward rejects optional/non-null -> required.
		nBase := cloneContract(t, nb)
		reqFalse := false
		contractField(nBase, "name").Required = &reqFalse
		contractField(nBase, "name").Nullable = &nullableTrue
		nCur := cloneContract(t, nBase)
		nCurReq := true
		contractField(nCur, "name").Required = &nCurReq
		if r := evaluateCompatibilityPair(t, nBase, nCur); r.Outcome != "fail" {
			t.Fatalf("backward nullable->required should fail: %+v", r.Findings)
		}
	})
	t.Run("explicit allowRemoveField override", func(t *testing.T) {
		fbase := cloneContract(t, base)
		fbase.Compatibility.Mode = "forward"
		fbase.Schema.UniqueKeys = nil
		fcur := cloneContract(t, fbase)
		fcur.Schema.Fields = removeFieldByName(fcur.Schema.Fields, "name")
		allow := false
		fcur.Compatibility.Rules = &client.ContractCompatibilityRules{AllowRemoveField: &allow}
		r := evaluateCompatibilityPair(t, fbase, fcur)
		if r.Outcome != "fail" || !strings.Contains(strings.Join(compatMessages(r), "\n"), `field "name" was removed`) {
			t.Fatalf("override disallow should reject optional removal: %+v", r.Findings)
		}
	})
}

func removeFieldByName(fields []client.ContractField, name string) []client.ContractField {
	out := make([]client.ContractField, 0, len(fields))
	for _, f := range fields {
		if f.Name != name {
			out = append(out, f)
		}
	}
	return out
}

func compatMessages(r client.ContractReport) []string {
	var out []string
	for _, f := range compatibilityFindings(r) {
		out = append(out, f.Message)
	}
	return out
}

func TestEvaluateDriftSchemaRemovalAndTypeChange(t *testing.T) {
	doc := mustContract(t, validCSVContract)
	doc.Compatibility.Mode = "none"
	drift := true
	doc.Expectations.Drift = &client.ContractDriftPolicy{
		Enabled:  &drift,
		Baseline: "previous-revision",
		Schema:   &client.ContractDriftSchemaPolicy{},
		Distribution: &client.ContractDriftDistributionPolicy{
			Enabled: new(bool),
		},
	}
	baseRev := client.DatasetRevisionRef{Repo: "orders", Ref: "c000000000000000", Kind: "commit", Commit: "c000000000000000", Branch: "master"}
	rev := client.DatasetRevisionRef{Repo: "orders", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"}
	baseline := []FileSource{fileSource("data.csv", "id,name,score\n1,a,1\n")}
	current := []FileSource{fileSource("data.csv", "id,score\n1,x\n")}
	r := Evaluate(Input{
		Contract: doc, ContractRef: client.ContractRef{Name: doc.Name, Version: 2, Hash: strings.Repeat("a", 64)},
		Revision: rev, PathGlob: "/*.csv", Files: current,
		BaselineRevision: &BaselineRevision{Revision: baseRev, Files: baseline},
	})
	codes := map[string]client.ContractFinding{}
	for _, f := range r.Findings {
		if f.Kind == "drift" {
			codes[f.Code] = f
		}
	}
	removed, ok := codes["drift_schema_removed_field"]
	if !ok || removed.Subject != "name" || !strings.Contains(removed.Message, `field "name" was removed compared with baseline`) {
		t.Fatalf("missing drift removed field finding: %+v", r.Findings)
	}
	changed, ok := codes["drift_schema_type_changed"]
	if !ok || changed.Subject != "score" || !strings.Contains(changed.Message, "type changed from int64 to string") {
		t.Fatalf("missing drift type change finding: %+v", r.Findings)
	}
	// Policy switches suppress each class explicitly.
	allowRemoved := true
	allowType := true
	doc.Expectations.Drift.Schema = &client.ContractDriftSchemaPolicy{
		AllowRemovedFields: &allowRemoved,
		AllowTypeChanges:   &allowType,
	}
	r2 := Evaluate(Input{
		Contract: doc, ContractRef: client.ContractRef{Name: doc.Name, Version: 2, Hash: strings.Repeat("a", 64)},
		Revision: rev, PathGlob: "/*.csv", Files: current,
		BaselineRevision: &BaselineRevision{Revision: baseRev, Files: baseline},
	})
	for _, f := range r2.Findings {
		if f.Kind == "drift" && (f.Code == "drift_schema_removed_field" || f.Code == "drift_schema_type_changed") {
			t.Fatalf("policy should suppress drift finding: %+v", f)
		}
	}
}

const expectationValidJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "expectations",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "label", "type": "string"},
      {"name": "prediction", "type": "string"},
      {"name": "category", "type": "string", "required": false, "nullable": true},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "note", "type": "string", "required": false, "nullable": true},
      {"name": "vec", "type": {"type": "list", "element": "float64"}, "required": false, "nullable": true}
    ]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {
    "maxNullRatio": 0.5,
    "maxRowReduction": 0.25,
    "maxDuplicateRatio": 0.25,
    "fieldExpectations": {
      "category": {"maxDuplicateRatio": 0.5},
      "score": {"maxNullRatio": 0.5}
    },
    "distribution": {
      "sampleSize": 100,
      "numericFields": ["score"],
      "categoricalFields": ["category"],
      "maxNullRatioDelta": 0.1,
      "maxDistinctRatioDelta": 0.2,
      "maxMeanShiftRatio": 0.3,
      "maxPSI": 0.25,
      "maxAddedCategories": 1,
      "maxRemovedCategories": 1,
      "maxCategoryShareDelta": 0.5
    },
    "embedding": {"field": "vec", "minDimensionality": 2, "maxDimensionality": 4},
    "modelEvaluation": {
      "expectedField": "label",
      "predictedField": "prediction",
      "minAccuracy": 0.75,
      "minPrecision": 0.7,
      "minRecall": 0.7,
      "minF1": 0.7,
      "maxRegression": 0.25
    }
  }
}`

func TestParseExpectationsValidationNewFields(t *testing.T) {
	doc, rep := Parse("expectations.json", []byte(expectationValidJSON))
	if !rep.Valid || len(rep.Diagnostics) != 0 {
		t.Fatalf("valid expectations contract rejected: %+v", rep.Diagnostics)
	}
	if doc.Expectations.MaxRowReduction == nil || *doc.Expectations.MaxRowReduction != 0.25 ||
		doc.Expectations.MaxDuplicateRatio == nil || *doc.Expectations.MaxDuplicateRatio != 0.25 ||
		doc.Expectations.Distribution == nil || len(doc.Expectations.Distribution.NumericFields) != 1 ||
		doc.Expectations.Embedding == nil || doc.Expectations.Embedding.Field != "vec" ||
		doc.Expectations.ModelEvaluation == nil || doc.Expectations.ModelEvaluation.ExpectedField != "label" {
		t.Fatalf("parsed new expectations = %+v", doc.Expectations)
	}

	cases := []struct {
		name string
		raw  string
		code string
		path string
	}{
		{
			name: "maxRowReduction out of range",
			raw:  strings.Replace(expectationValidJSON, `"maxRowReduction": 0.25`, `"maxRowReduction": 1.5`, 1),
			code: "invalid_value", path: "expectations.maxRowReduction",
		},
		{
			name: "maxDuplicateRatio out of range",
			raw:  strings.Replace(expectationValidJSON, `"maxDuplicateRatio": 0.25`, `"maxDuplicateRatio": -0.1`, 1),
			code: "invalid_value", path: "expectations.maxDuplicateRatio",
		},
		{
			name: "field maxDuplicateRatio out of range",
			raw:  strings.Replace(expectationValidJSON, `"category": {"maxDuplicateRatio": 0.5}`, `"category": {"maxDuplicateRatio": 2}`, 1),
			code: "invalid_value", path: "expectations.fieldExpectations.category.maxDuplicateRatio",
		},
		{
			name: "distribution sampleSize zero",
			raw:  strings.Replace(expectationValidJSON, `"sampleSize": 100`, `"sampleSize": 0`, 1),
			code: "invalid_value", path: "expectations.distribution.sampleSize",
		},
		{
			name: "distribution negative PSI",
			raw:  strings.Replace(expectationValidJSON, `"maxPSI": 0.25`, `"maxPSI": -0.1`, 1),
			code: "invalid_value", path: "expectations.distribution.maxPSI",
		},
		{
			name: "distribution undeclared field",
			raw:  strings.Replace(expectationValidJSON, `"numericFields": ["score"]`, `"numericFields": ["missing"]`, 1),
			code: "invalid_value", path: "expectations.distribution.numericFields[0]",
		},
		{
			name: "distribution unknown field",
			raw:  strings.Replace(expectationValidJSON, `"maxPSI": 0.25`, `"maxPSI": 0.25, "bogus": true`, 1),
			code: "unknown_field", path: "expectations.distribution.bogus",
		},
		{
			name: "embedding missing bounds",
			raw:  strings.Replace(expectationValidJSON, `"embedding": {"field": "vec", "minDimensionality": 2, "maxDimensionality": 4}`, `"embedding": {"field": "vec"}`, 1),
			code: "invalid_value", path: "expectations.embedding.dimensionality",
		},
		{
			name: "embedding undeclared field",
			raw:  strings.Replace(expectationValidJSON, `"embedding": {"field": "vec"`, `"embedding": {"field": "missing"`, 1),
			code: "invalid_value", path: "expectations.embedding.field",
		},
		{
			name: "embedding inverted range",
			raw:  strings.Replace(expectationValidJSON, `"minDimensionality": 2, "maxDimensionality": 4`, `"minDimensionality": 5, "maxDimensionality": 4`, 1),
			code: "invalid_value", path: "expectations.embedding.minDimensionality",
		},
		{
			name: "embedding exact outside range",
			raw:  strings.Replace(expectationValidJSON, `"minDimensionality": 2, "maxDimensionality": 4`, `"dimensionality": 5, "minDimensionality": 2, "maxDimensionality": 4`, 1),
			code: "invalid_value", path: "expectations.embedding.dimensionality",
		},
		{
			name: "modelEvaluation same field",
			raw:  strings.Replace(expectationValidJSON, `"predictedField": "prediction"`, `"predictedField": "label"`, 1),
			code: "invalid_value", path: "expectations.modelEvaluation.predictedField",
		},
		{
			name: "modelEvaluation threshold out of range",
			raw:  strings.Replace(expectationValidJSON, `"minAccuracy": 0.75`, `"minAccuracy": 1.2`, 1),
			code: "invalid_value", path: "expectations.modelEvaluation.minAccuracy",
		},
		{
			name: "modelEvaluation unknown field",
			raw: strings.Replace(expectationValidJSON,
				`"minAccuracy": 0.75,
      "minPrecision": 0.7,
      "minRecall": 0.7,
      "minF1": 0.7,
      "maxRegression": 0.25`,
				`"bogus": 1`, 1),
			code: "unknown_field", path: "expectations.modelEvaluation.bogus",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rep := Parse("bad.json", []byte(tc.raw))
			if rep.Valid {
				t.Fatalf("invalid contract accepted: %+v", rep)
			}
			for _, d := range rep.Diagnostics {
				if d.Code == tc.code && d.Path == tc.path {
					return
				}
			}
			t.Fatalf("diagnostics %+v missing code=%s path=%s", rep.Diagnostics, tc.code, tc.path)
		})
	}
	// Unknown distribution field is rejected by strict parsing.
	unknown := strings.Replace(expectationValidJSON, `"sampleSize": 100,`, `"sampleSize": 100, "extra": 1,`, 1)
	if _, rep := Parse("unknown.json", []byte(unknown)); rep.Valid {
		t.Fatal("unknown distribution key accepted")
	}
	// Missing model thresholds is a semantic validation error.
	noThresholds := strings.Replace(expectationValidJSON,
		`,
      "minAccuracy": 0.75,
      "minPrecision": 0.7,
      "minRecall": 0.7,
      "minF1": 0.7,
      "maxRegression": 0.25`, ``, 1)
	if _, rep := Parse("thresholds.json", []byte(noThresholds)); rep.Valid {
		t.Fatal("modelEvaluation without thresholds accepted")
	}
}

func expectationEvalInput(doc *client.DatasetContract, glob string, at time.Time, files ...FileSource) Input {
	return Input{
		Contract: doc,
		ContractRef: client.ContractRef{
			Name: doc.Name, Version: 1, Hash: strings.Repeat("a", 64),
		},
		Revision:       client.DatasetRevisionRef{Repo: "ds", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"},
		PathGlob:       glob,
		EvaluationTime: at,
		Files:          files,
	}
}

func expectationFindings(r client.ContractReport) []client.ContractFinding {
	var out []client.ContractFinding
	for _, f := range r.Findings {
		if f.Kind == "expectation" {
			out = append(out, f)
		}
	}
	return out
}

func expectationStatus(r client.ContractReport) string {
	for _, c := range r.Checks {
		if c.Kind == "expectations" {
			return c.Status
		}
	}
	return ""
}

func jsonlContract(t *testing.T, expectations string) *client.DatasetContract {
	t.Helper()
	raw := `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "ml-data",
  "format": {"type": "jsonl"},
  "schema": {"fields": [
    {"name": "id", "type": "int64"},
    {"name": "category", "type": "string", "required": false, "nullable": true},
    {"name": "score", "type": "float64", "required": false, "nullable": true},
    {"name": "note", "type": "string", "required": false, "nullable": true},
    {"name": "label", "type": "string", "required": false, "nullable": true},
    {"name": "prediction", "type": "string", "required": false, "nullable": true},
    {"name": "vec", "type": {"type": "list", "element": "float64"}, "required": false, "nullable": true}
  ]},
  "compatibility": {"mode": "none"},
  "expectations": ` + expectations + `
}`
	return mustContract(t, raw)
}

func TestEvaluateNullAndDuplicateExpectations(t *testing.T) {
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	doc := jsonlContract(t, `{
    "maxNullRatio": 0.25,
    "maxDuplicateRatio": 0.25,
    "fieldExpectations": {
      "category": {"maxNullRatio": 0.5, "maxDuplicateRatio": 0.5}
    }
  }`)
	// Duplicate row ratio 1/4 = 0.25 is exactly at the boundary, the
	// category field null ratio is 2/4 = 0.5 at its boundary, and the
	// category field duplicate ratio is 1/2 = 0.5 at its boundary.
	rows := `{"id":1,"category":"A"}
{"id":2,"category":null}
{"id":2,"category":null}
{"id":4,"category":"A"}
`
	pass := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", rows)))
	if pass.Outcome != "pass" || expectationStatus(pass) != "passed" {
		t.Fatalf("boundary expectation should pass: outcome=%s status=%s findings=%+v", pass.Outcome, expectationStatus(pass), pass.Findings)
	}
	// Global null ratio 11/28 = 0.3929 and duplicate rows 2/4 = 0.5 fail.
	badRows := `{"id":1,"category":null,"score":null,"note":null}
{"id":1,"category":null,"score":null,"note":null}
{"id":1,"category":null,"score":null,"note":null}
{"id":2,"category":"B","score":null,"note":null}
`
	bad := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", badRows)))
	if bad.Outcome != "fail" || expectationStatus(bad) != "failed" {
		t.Fatalf("expected threshold failure: outcome=%s status=%s findings=%+v", bad.Outcome, expectationStatus(bad), bad.Findings)
	}
	fs := expectationFindings(bad)
	var sawGlobalNull, sawGlobalDup, sawFieldNull, sawFieldDup bool
	for _, f := range fs {
		if f.Code != "expectation_failed" {
			continue
		}
		switch f.Subject {
		case "maxNullRatio":
			sawGlobalNull = true
			if !strings.Contains(f.Message, "null ratio 0.3929 exceeds maxNullRatio 0.2500") || f.Evidence == nil || f.Evidence.SampleSize == nil || *f.Evidence.SampleSize != 4 {
				t.Fatalf("maxNullRatio diagnostic = %+v", f)
			}
		case "maxDuplicateRatio":
			sawGlobalDup = true
			if !strings.Contains(f.Message, "duplicate row ratio 0.5000 exceeds maxDuplicateRatio 0.2500") || f.Evidence == nil || f.Evidence.Metric != "duplicateRatio" {
				t.Fatalf("maxDuplicateRatio diagnostic = %+v", f)
			}
		case "category":
			if strings.Contains(f.Message, "null ratio") {
				sawFieldNull = true
				if !strings.Contains(f.Message, "field \"category\" null ratio 0.7500 exceeds maxNullRatio 0.5000") {
					t.Fatalf("field null diagnostic = %+v", f)
				}
			}
			if strings.Contains(f.Message, "duplicate ratio") {
				sawFieldDup = true
			}
		}
	}
	if !sawGlobalNull || !sawGlobalDup {
		t.Fatalf("missing global expectations diagnostics: %+v", fs)
	}
	if !sawFieldNull {
		t.Fatalf("missing field null diagnostic: %+v", fs)
	}
	_ = sawFieldDup

	// Per-field duplicate ratio excludes null values: non-null values A,A,B
	// have one duplicate, ratio 1/3 = 0.333..., which exceeds 0.33 and passes
	// a 0.34 bound.
	fieldDupDoc := jsonlContract(t, `{"fieldExpectations": {"category": {"maxDuplicateRatio": 0.33}}}`)
	fdRows := `{"id":1,"category":"A"}
{"id":2,"category":"A"}
{"id":3,"category":"B"}
{"id":4,"category":null}
`
	fdFail := Evaluate(expectationEvalInput(fieldDupDoc, "/*.jsonl", at, fileSource("data.jsonl", fdRows)))
	hit := false
	for _, f := range expectationFindings(fdFail) {
		if f.Subject == "category" && strings.Contains(f.Message, "duplicate ratio 0.3333 exceeds maxDuplicateRatio 0.3300") {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("missing field duplicate ratio diagnostic: %+v", fdFail.Findings)
	}
	fieldDupPass := jsonlContract(t, `{"fieldExpectations": {"category": {"maxDuplicateRatio": 0.34}}}`)
	if r := Evaluate(expectationEvalInput(fieldDupPass, "/*.jsonl", at, fileSource("data.jsonl", fdRows))); expectationStatus(r) != "passed" {
		t.Fatalf("field duplicate ratio below threshold should pass: %+v", r.Findings)
	}
	// Global null ratio boundary: two fields over four rows with two null
	// cells is exactly 0.25 and passes; three null cells (0.375) fails.
	twoFieldDoc := mustContract(t, `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "two-fields",
  "format": {"type": "jsonl"},
  "schema": {"fields": [
    {"name": "id", "type": "int64"},
    {"name": "value", "type": "string", "required": false, "nullable": true}
  ]},
  "compatibility": {"mode": "none"},
  "expectations": {"maxNullRatio": 0.25}
}`)
	nullBoundaryPass := `{"id":1,"value":"a"}
{"id":2,"value":null}
{"id":3,"value":"b"}
{"id":4,"value":null}
`
	if r := Evaluate(expectationEvalInput(twoFieldDoc, "/*.jsonl", at, fileSource("data.jsonl", nullBoundaryPass))); expectationStatus(r) != "passed" {
		t.Fatalf("global null ratio boundary should pass: %+v", r.Findings)
	}
	nullBoundaryFail := `{"id":1,"value":null}
{"id":2,"value":null}
{"id":3,"value":null}
{"id":4,"value":"b"}
`
	if r := Evaluate(expectationEvalInput(twoFieldDoc, "/*.jsonl", at, fileSource("data.jsonl", nullBoundaryFail))); expectationStatus(r) != "failed" {
		t.Fatalf("global null ratio above boundary should fail: %+v", r.Findings)
	}
}

func TestEvaluateRowReductionExpectation(t *testing.T) {
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	doc := jsonlContract(t, `{"maxRowReduction": 0.25}`)
	baselineRev := &BaselineRevision{
		Revision: client.DatasetRevisionRef{Repo: "ds", Ref: "c000000000000000", Kind: "commit", Commit: "c000000000000000", Branch: "master"},
		Files: []FileSource{fileSource("base.jsonl", `{"id":1}
{"id":2}
{"id":3}
{"id":4}
`)},
	}
	baseInput := func(rows string) Input {
		in := expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", rows))
		in.BaselineRevision = baselineRev
		return in
	}
	// 3 of 4 rows => 0.25 exactly at the threshold passes.
	pass := Evaluate(baseInput(`{"id":1}
{"id":2}
{"id":3}
`))
	if pass.Outcome != "pass" || expectationStatus(pass) != "passed" {
		t.Fatalf("row reduction boundary should pass: %+v", pass.Findings)
	}
	// 2 of 4 rows => 0.50 fails with bounded evidence.
	fail := Evaluate(baseInput(`{"id":1}
{"id":2}
`))
	if fail.Outcome != "fail" || expectationStatus(fail) != "failed" {
		t.Fatalf("row reduction should fail: outcome=%s status=%s findings=%+v", fail.Outcome, expectationStatus(fail), fail.Findings)
	}
	hit := false
	for _, f := range expectationFindings(fail) {
		if f.Subject == "maxRowReduction" && strings.Contains(f.Message, "row reduction 0.5000 exceeds maxRowReduction 0.2500") {
			if f.Evidence == nil || f.Evidence.BaselineCommit != baselineRev.Revision.Commit ||
				f.Evidence.Metric != "rowReduction" || f.Evidence.BaselineValue != 4 || f.Evidence.ObservedValue != 2 {
				t.Fatalf("row reduction evidence = %+v", f.Evidence)
			}
			hit = true
		}
	}
	if !hit {
		t.Fatalf("missing row reduction diagnostic: %+v", fail.Findings)
	}
	// More current rows than baseline is not a reduction.
	if r := Evaluate(baseInput(`{"id":1}
{"id":2}
{"id":3}
{"id":4}
{"id":5}
`)); expectationStatus(r) != "passed" {
		t.Fatalf("row growth should pass: %+v", r.Findings)
	}
	// Missing baseline is explicit unavailable evidence, never a pass.
	noBase := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", `{"id":1}
`)))
	if noBase.Outcome == "pass" || expectationStatus(noBase) != "unavailable" {
		t.Fatalf("missing baseline should be unavailable: outcome=%s status=%s findings=%+v", noBase.Outcome, expectationStatus(noBase), noBase.Findings)
	}
	foundGap := false
	for _, g := range noBase.Gaps {
		if g.Code == "baseline_unavailable" {
			foundGap = true
		}
	}
	foundUnavailable := false
	for _, f := range expectationFindings(noBase) {
		if f.Code == "expectation_unavailable" && f.Subject == "maxRowReduction" {
			foundUnavailable = true
		}
	}
	if !foundGap || !foundUnavailable {
		t.Fatalf("missing baseline diagnostics: gaps=%+v findings=%+v", noBase.Gaps, noBase.Findings)
	}
	// Empty baseline cannot define a reduction ratio.
	emptyBase := &BaselineRevision{
		Revision: baselineRev.Revision,
		Files:    []FileSource{fileSource("base.jsonl", "")},
	}
	emptyIn := expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", `{"id":1}
`))
	emptyIn.BaselineRevision = emptyBase
	if r := Evaluate(emptyIn); expectationStatus(r) != "unavailable" {
		t.Fatalf("empty baseline should be unavailable: %+v", r)
	}
}

func TestEvaluateDistributionAndCategoryExpectations(t *testing.T) {
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	doc := jsonlContract(t, `{
    "distribution": {
      "sampleSize": 100,
      "numericFields": ["score"],
      "categoricalFields": ["category"],
      "maxNullRatioDelta": 0.25,
      "maxDistinctRatioDelta": 0.5,
      "maxMeanShiftRatio": 0.5,
      "maxPSI": 0.25,
      "maxAddedCategories": 0,
      "maxRemovedCategories": 0,
      "maxCategoryShareDelta": 0.25
    }
  }`)
	baselineRows := `{"id":1,"category":"A","score":1,"note":"x"}
{"id":2,"category":"A","score":2,"note":"x"}
{"id":3,"category":"B","score":3,"note":"x"}
{"id":4,"category":"B","score":4,"note":"x"}
`
	baseRev := client.DatasetRevisionRef{Repo: "ds", Ref: "c000000000000000", Kind: "commit", Commit: "c000000000000000", Branch: "master"}
	input := func(current string) Input {
		in := expectationEvalInput(doc, "/*.jsonl", at, fileSource("current.jsonl", current))
		in.BaselineRevision = &BaselineRevision{Revision: baseRev, Files: []FileSource{fileSource("base.jsonl", baselineRows)}}
		return in
	}
	// Identical distributions pass.
	if r := Evaluate(input(baselineRows)); r.Outcome != "pass" || expectationStatus(r) != "passed" {
		t.Fatalf("identical distribution should pass: outcome=%s status=%s findings=%+v", r.Outcome, expectationStatus(r), r.Findings)
	}
	// Changed categories, mean, and null ratio fail with diagnostics.
	changedRows := `{"id":5,"category":"A","score":11,"note":null}
{"id":6,"category":"A","score":12,"note":null}
{"id":7,"category":"C","score":13,"note":"y"}
{"id":8,"category":"C","score":14,"note":"y"}
`
	fail := Evaluate(input(changedRows))
	if fail.Outcome != "fail" || expectationStatus(fail) != "failed" {
		t.Fatalf("changed distribution should fail: outcome=%s status=%s findings=%+v", fail.Outcome, expectationStatus(fail), fail.Findings)
	}
	var sawNull, sawDistinct, sawMean, sawPSI, sawAdded, sawRemoved, sawShare bool
	metrics := map[string]client.ContractMetric{}
	for _, m := range fail.Metrics {
		metrics[m.Name+"|"+m.Field] = m
	}
	for _, f := range expectationFindings(fail) {
		if f.Code != "expectation_failed" {
			continue
		}
		switch {
		case f.Subject == "note" && strings.Contains(f.Message, "null ratio changed by 0.5000"):
			sawNull = true
		case f.Subject == "id" && strings.Contains(f.Message, "distinct ratio changed"):
			sawDistinct = true
		case f.Subject == "score" && strings.Contains(f.Message, "mean shifted by ratio"):
			sawMean = true
		case f.Subject == "score" && strings.Contains(f.Message, "numeric distribution shifted (PSI"):
			sawPSI = true
		case f.Subject == "category" && strings.Contains(f.Message, "added 1 categories") && strings.Contains(f.Message, "[C]"):
			sawAdded = true
			if f.Evidence == nil || f.Evidence.Metric != "addedCategories" {
				t.Fatalf("added category evidence = %+v", f.Evidence)
			}
		case f.Subject == "category" && strings.Contains(f.Message, "removed 1 categories") && strings.Contains(f.Message, "[B]"):
			sawRemoved = true
		case f.Subject == "category" && strings.Contains(f.Message, "category share changed"):
			sawShare = true
		}
	}
	if !sawNull || !sawMean || !sawPSI || !sawAdded || !sawRemoved || !sawShare {
		t.Fatalf("missing distribution diagnostics: null=%t distinct=%t mean=%t psi=%t added=%t removed=%t share=%t findings=%+v",
			sawNull, sawDistinct, sawMean, sawPSI, sawAdded, sawRemoved, sawShare, fail.Findings)
	}
	for _, want := range []string{"nullRatio|note", "mean|score", "psi|score", "addedCategories|category", "removedCategories|category", "categoryShareDelta|category"} {
		m, ok := metrics[want]
		if !ok || m.Status != "breaking" {
			t.Fatalf("missing breaking metric %s: %+v", want, metrics)
		}
	}
	// Boundary: null ratio delta 0.25 and category share delta 0.25 pass.
	boundary := jsonlContract(t, `{
    "distribution": {
      "numericFields": [],
      "categoricalFields": ["category"],
      "maxNullRatioDelta": 0.25,
      "maxCategoryShareDelta": 0.25
    }
  }`)
	baseBoundary := `{"id":1,"category":"A","note":"x"}
{"id":2,"category":"A","note":"x"}
{"id":3,"category":"B","note":"x"}
{"id":4,"category":"B","note":"x"}
`
	curBoundary := `{"id":5,"category":"A","note":null}
{"id":6,"category":"A","note":"x"}
{"id":7,"category":"B","note":"x"}
{"id":8,"category":"B","note":"x"}
`
	in := expectationEvalInput(boundary, "/*.jsonl", at, fileSource("current.jsonl", curBoundary))
	in.BaselineRevision = &BaselineRevision{Revision: baseRev, Files: []FileSource{fileSource("base.jsonl", baseBoundary)}}
	if r := Evaluate(in); expectationStatus(r) != "passed" {
		t.Fatalf("distribution boundary should pass: %+v", r.Findings)
	}
	// Sample size bounds deterministic metric computation to the prefix.
	sampleDoc := jsonlContract(t, `{
    "distribution": {
      "sampleSize": 2,
      "categoricalFields": ["category"],
      "maxAddedCategories": 0
    }
  }`)
	sampleBase := `{"id":1,"category":"A"}
{"id":2,"category":"A"}
{"id":3,"category":"B"}
{"id":4,"category":"B"}
`
	// First two rows match baseline prefix; later new category is outside sample.
	sampleCurrent := `{"id":1,"category":"A"}
{"id":2,"category":"A"}
{"id":3,"category":"Z"}
{"id":4,"category":"Z"}
`
	in = expectationEvalInput(sampleDoc, "/*.jsonl", at, fileSource("current.jsonl", sampleCurrent))
	in.BaselineRevision = &BaselineRevision{Revision: baseRev, Files: []FileSource{fileSource("base.jsonl", sampleBase)}}
	r1 := Evaluate(in)
	r2 := Evaluate(in)
	if expectationStatus(r1) != "passed" || len(expectationFindings(r1)) != 0 {
		t.Fatalf("sample prefix should pass: %+v", r1.Findings)
	}
	if len(r1.Metrics) != len(r2.Metrics) || r1.Metrics[0].Current != r2.Metrics[0].Current {
		t.Fatalf("sampled distribution metrics are not deterministic: %+v vs %+v", r1.Metrics, r2.Metrics)
	}
	for _, f := range expectationFindings(r1) {
		if f.Evidence != nil && f.Evidence.SampleSize != nil && *f.Evidence.SampleSize > 2 {
			t.Fatalf("sample evidence exceeds sampleSize: %+v", f)
		}
	}
	// Missing baseline is unavailable, and disabled distribution skips.
	noBase := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("current.jsonl", baselineRows)))
	if expectationStatus(noBase) != "unavailable" || noBase.Outcome == "pass" {
		t.Fatalf("distribution without baseline should be unavailable: outcome=%s status=%s", noBase.Outcome, expectationStatus(noBase))
	}
	doc.Expectations.Distribution.Enabled = new(false)
	if r := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("current.jsonl", baselineRows))); expectationStatus(r) != "passed" {
		t.Fatalf("disabled distribution should be skipped: %+v", r.Findings)
	}
}

func TestEvaluateEmbeddingDimensionalityExpectation(t *testing.T) {
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	doc := jsonlContract(t, `{"embedding": {"field": "vec", "dimensionality": 3}}`)
	rows := `{"id":1,"vec":[0.1,0.2,0.3]}
{"id":2,"vec":[1,2,3]}
{"id":3,"vec":null}
`
	if r := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", rows))); r.Outcome != "pass" || expectationStatus(r) != "passed" {
		t.Fatalf("matching embedding dimensionality should pass: %+v", r.Findings)
	}
	mismatch := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", `{"id":1,"vec":[0.1,0.2]}
{"id":2,"vec":[1,2,3]}
`)))
	if mismatch.Outcome != "fail" || expectationStatus(mismatch) != "failed" {
		t.Fatalf("embedding mismatch should fail: outcome=%s status=%s findings=%+v", mismatch.Outcome, expectationStatus(mismatch), mismatch.Findings)
	}
	hit := false
	for _, f := range expectationFindings(mismatch) {
		if f.Subject == "vec" && strings.Contains(f.Message, "embedding dimensionality 2 does not match expected 3") {
			if f.Evidence == nil || f.Evidence.Metric != "embeddingDimensionality" || f.Actual != 2 || f.Expected != 3 {
				t.Fatalf("embedding mismatch diagnostic = %+v", f)
			}
			hit = true
		}
	}
	if !hit {
		t.Fatalf("missing embedding mismatch diagnostic: %+v", mismatch.Findings)
	}
	// Range boundaries pass; outside fails.
	rangeDoc := jsonlContract(t, `{"embedding": {"field": "vec", "minDimensionality": 2, "maxDimensionality": 4}}`)
	for _, vec := range []string{"[1,2]", "[1,2,3,4]"} {
		if r := Evaluate(expectationEvalInput(rangeDoc, "/*.jsonl", at, fileSource("data.jsonl", `{"id":1,"vec":`+vec+`}`))); expectationStatus(r) != "passed" {
			t.Fatalf("range boundary %s should pass: %+v", vec, r.Findings)
		}
	}
	for _, vec := range []string{"[1]", "[1,2,3,4,5]"} {
		r := Evaluate(expectationEvalInput(rangeDoc, "/*.jsonl", at, fileSource("data.jsonl", `{"id":1,"vec":`+vec+`}`)))
		if expectationStatus(r) != "failed" {
			t.Fatalf("range violation %s should fail: %+v", vec, r.Findings)
		}
	}
	// Non-vector non-null value fails with a clear diagnostic; null-only
	// vector column is unavailable evidence.
	malformed := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", `{"id":1,"vec":"not-a-vector"}`)))
	sawMalformed := false
	for _, f := range expectationFindings(malformed) {
		if f.Subject == "vec" && strings.Contains(f.Message, "not an embedding vector") {
			sawMalformed = true
		}
	}
	if !sawMalformed {
		t.Fatalf("missing malformed embedding diagnostic: %+v", malformed.Findings)
	}
	allNull := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", `{"id":1,"vec":null}
{"id":2}
`)))
	if expectationStatus(allNull) != "unavailable" || allNull.Outcome == "pass" {
		t.Fatalf("all-null embedding should be unavailable: outcome=%s status=%s", allNull.Outcome, expectationStatus(allNull))
	}
}

func TestEvaluateModelEvaluationExpectations(t *testing.T) {
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	doc := jsonlContract(t, `{
    "modelEvaluation": {
      "expectedField": "label",
      "predictedField": "prediction",
      "minAccuracy": 0.75,
      "minPrecision": 0.8,
      "minRecall": 0.8,
      "minF1": 0.77
    }
  }`)
	rows := `{"id":1,"label":"cat","prediction":"cat"}
{"id":2,"label":"dog","prediction":"dog"}
{"id":3,"label":"cat","prediction":"dog"}
{"id":4,"label":"bird","prediction":"bird"}
{"id":5,"label":"","prediction":""}
`
	// Accuracy 0.75, macro precision/recall 0.8333, macro F1 0.7778 all at
	// or above the thresholds.
	pass := Evaluate(expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", rows)))
	if pass.Outcome != "pass" || expectationStatus(pass) != "passed" {
		t.Fatalf("model evaluation should pass: outcome=%s status=%s findings=%+v", pass.Outcome, expectationStatus(pass), pass.Findings)
	}
	// Raise thresholds to force each metric failure with diagnostics.
	strict := jsonlContract(t, `{
    "modelEvaluation": {
      "expectedField": "label",
      "predictedField": "prediction",
      "minAccuracy": 0.76,
      "minPrecision": 0.9,
      "minRecall": 0.9,
      "minF1": 0.9
    }
  }`)
	fail := Evaluate(expectationEvalInput(strict, "/*.jsonl", at, fileSource("data.jsonl", rows)))
	if fail.Outcome != "fail" || expectationStatus(fail) != "failed" {
		t.Fatalf("model evaluation should fail: outcome=%s status=%s findings=%+v", fail.Outcome, expectationStatus(fail), fail.Findings)
	}
	seen := map[string]bool{}
	for _, f := range expectationFindings(fail) {
		if f.Code != "expectation_failed" || f.Evidence == nil {
			continue
		}
		switch f.Field {
		case "accuracy":
			seen["accuracy"] = true
			if !strings.Contains(f.Message, "accuracy 0.7500 is below minAccuracy 0.7600") || f.Evidence.SampleSize == nil || *f.Evidence.SampleSize != 4 {
				t.Fatalf("accuracy diagnostic = %+v", f)
			}
		case "precision":
			seen["precision"] = true
		case "recall":
			seen["recall"] = true
		case "f1":
			seen["f1"] = true
		}
	}
	for _, metric := range []string{"accuracy", "precision", "recall", "f1"} {
		if !seen[metric] {
			t.Fatalf("missing model metric diagnostic %s: %+v", metric, fail.Findings)
		}
	}
	// Regression against a perfect baseline: accuracy drop 0.25.
	baseRev := client.DatasetRevisionRef{Repo: "ds", Ref: "c000000000000000", Kind: "commit", Commit: "c000000000000000", Branch: "master"}
	perfect := `{"id":1,"label":"cat","prediction":"cat"}
{"id":2,"label":"dog","prediction":"dog"}
{"id":3,"label":"cat","prediction":"cat"}
{"id":4,"label":"bird","prediction":"bird"}
`
	regDoc := jsonlContract(t, `{
    "modelEvaluation": {
      "expectedField": "label",
      "predictedField": "prediction",
      "maxRegression": 0.2
    }
  }`)
	regInput := expectationEvalInput(regDoc, "/*.jsonl", at, fileSource("data.jsonl", rows))
	regInput.BaselineRevision = &BaselineRevision{Revision: baseRev, Files: []FileSource{fileSource("base.jsonl", perfect)}}
	reg := Evaluate(regInput)
	if reg.Outcome != "fail" || expectationStatus(reg) != "failed" {
		t.Fatalf("model regression should fail: outcome=%s status=%s findings=%+v", reg.Outcome, expectationStatus(reg), reg.Findings)
	}
	sawRegression := false
	for _, f := range expectationFindings(reg) {
		if f.Subject == "modelEvaluation" && f.Field == "accuracy" && strings.Contains(f.Message, "accuracy regressed by 0.2500 from baseline 1.0000") {
			if f.Evidence == nil || f.Evidence.BaselineCommit != baseRev.Commit || f.Evidence.Metric != "modelEvaluation.accuracy" {
				t.Fatalf("regression evidence = %+v", f.Evidence)
			}
			sawRegression = true
		}
	}
	if !sawRegression {
		t.Fatalf("missing model regression diagnostic: %+v", reg.Findings)
	}
	// Exactly at maxRegression boundary passes.
	boundaryDoc := jsonlContract(t, `{
    "modelEvaluation": {
      "expectedField": "label",
      "predictedField": "prediction",
      "maxRegression": 0.25
    }
  }`)
	bInput := expectationEvalInput(boundaryDoc, "/*.jsonl", at, fileSource("data.jsonl", rows))
	bInput.BaselineRevision = &BaselineRevision{Revision: baseRev, Files: []FileSource{fileSource("base.jsonl", perfect)}}
	if r := Evaluate(bInput); r.Outcome == "fail" || expectationStatus(r) == "failed" {
		// F1 drop is 2/9 ~ 0.2222 and precision/recall drop 1/6, all <= .25.
		t.Fatalf("regression boundary should pass: outcome=%s status=%s findings=%+v", r.Outcome, expectationStatus(r), r.Findings)
	}
	// Missing baseline for regression is unavailable evidence.
	noBaseInput := expectationEvalInput(regDoc, "/*.jsonl", at, fileSource("data.jsonl", rows))
	noBase := Evaluate(noBaseInput)
	if expectationStatus(noBase) != "unavailable" || noBase.Outcome == "pass" {
		t.Fatalf("model regression without baseline should be unavailable: outcome=%s status=%s", noBase.Outcome, expectationStatus(noBase))
	}
	// No expected/predicted rows is unavailable.
	emptyInput := expectationEvalInput(doc, "/*.jsonl", at, fileSource("data.jsonl", `{"id":1,"label":null,"prediction":null}`))
	if r := Evaluate(emptyInput); expectationStatus(r) != "unavailable" {
		t.Fatalf("missing model rows should be unavailable: %+v", r.Findings)
	}
}
