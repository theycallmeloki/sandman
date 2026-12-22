package contracts

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const schemaParityContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "parity",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"},
      {"name": "parent_id", "type": "int64", "required": false, "nullable": true},
      {"name": "code", "type": "string"},
      {"name": "region", "type": "string"},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "state", "type": "string", "required": false, "nullable": true, "constraints": {"enum": ["active", "paused"]}}
    ],
    "primaryKey": ["id"],
    "uniqueKeys": [{"name": "code_region", "fields": ["code", "region"]}],
    "foreignKeys": [{"name": "parent", "fields": ["parent_id"], "references": ["id"]}]
  },
  "compatibility": {"mode": "none"},
  "expectations": {"recordCount": {"min": 1, "max": 10}}
}`

const schemaParityDiagnosticsGolden = `[
  {
    "code": "schema_constraint_violation",
    "kind": "schema",
    "severity": "breaking",
    "subject": "state",
    "field": "state",
    "path": "parity.csv",
    "message": "field \"state\" value is not in enum",
    "actual": "bogus"
  },
  {
    "code": "schema_key_violation",
    "kind": "schema",
    "severity": "breaking",
    "subject": "code_region",
    "field": "code,region",
    "path": "parity.csv",
    "message": "unique key code_region over fields [code,region] is violated by duplicate values [A,x]",
    "expected": [
      "code",
      "region"
    ],
    "actual": [
      "A",
      "x"
    ]
  },
  {
    "code": "schema_key_violation",
    "kind": "schema",
    "severity": "breaking",
    "subject": "id",
    "field": "id",
    "path": "parity.csv",
    "message": "primary key values must be unique across records",
    "expected": [
      "id"
    ],
    "actual": "n:1"
  },
  {
    "code": "schema_missing_field",
    "kind": "schema",
    "severity": "breaking",
    "subject": "name",
    "field": "name",
    "path": "missing.csv",
    "message": "required field \"name\" is missing",
    "expected": "name"
  },
  {
    "code": "schema_null_violation",
    "kind": "schema",
    "severity": "breaking",
    "subject": "id",
    "field": "id",
    "path": "parity.csv",
    "message": "field \"id\" is null but nullable=false",
    "expected": false
  },
  {
    "code": "schema_reference_violation",
    "kind": "schema",
    "severity": "breaking",
    "subject": "parent",
    "field": "parent_id",
    "path": "parity.csv",
    "message": "foreign key parent values [99] in fields [parent_id] have no matching values in referenced fields [id]",
    "expected": [
      "id"
    ],
    "actual": [
      99
    ]
  },
  {
    "code": "schema_type_mismatch",
    "kind": "schema",
    "severity": "breaking",
    "subject": "score",
    "field": "score",
    "path": "parity.csv",
    "message": "field \"score\" must be a number",
    "actual": "notfloat"
  },
  {
    "code": "schema_unexpected_field",
    "kind": "schema",
    "severity": "breaking",
    "subject": "extra",
    "field": "extra",
    "path": "parity.csv",
    "message": "unexpected field \"extra\" is not declared in schema",
    "actual": "extra"
  }
]`

const schemaParityReportGolden = `{
  "schemaVersion": 1,
  "contract": {
    "name": "parity",
    "version": 1,
    "hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  },
  "revision": {
    "repo": "parity",
    "ref": "master",
    "kind": "branch",
    "commit": "c111111111111111",
    "branch": "master"
  },
  "pathGlob": "/*.csv",
  "baseline": null,
  "evaluatedAt": "2026-01-02T03:04:05Z",
  "evaluationKey": "__EVALUATION_KEY__",
  "outcome": "pass",
  "checks": [
    {
      "kind": "format",
      "status": "passed",
      "required": true,
      "findings": 0,
      "summary": "format passed (findings=0)"
    },
    {
      "kind": "schema",
      "status": "passed",
      "required": true,
      "findings": 0,
      "summary": "schema passed (findings=0)"
    },
    {
      "kind": "compatibility",
      "status": "skipped",
      "required": true,
      "findings": 0,
      "summary": "compatibility skipped (findings=0)"
    },
    {
      "kind": "expectations",
      "status": "passed",
      "required": true,
      "findings": 0,
      "summary": "expectations passed (findings=0)"
    },
    {
      "kind": "drift",
      "status": "skipped",
      "required": false,
      "findings": 0,
      "summary": "drift skipped (findings=0)"
    }
  ],
  "findings": [],
  "metrics": [],
  "profile": {
    "files": 2,
    "records": 2,
    "bytes": 48,
    "fields": [
      {
        "name": "id",
        "present": true,
        "observedType": "int64",
        "nullRatio": 0,
        "distinctCount": 2,
        "minimum": 1,
        "maximum": 2,
        "mean": 1.5
      },
      {
        "name": "name",
        "present": true,
        "observedType": "string",
        "nullRatio": 0,
        "distinctCount": 2
      },
      {
        "name": "score",
        "present": true,
        "observedType": "float64",
        "nullCount": 1,
        "nullRatio": 0.5,
        "distinctCount": 1,
        "minimum": 1.5,
        "maximum": 1.5,
        "mean": 1.5
      }
    ],
    "truncated": false
  },
  "gaps": [],
  "complete": true,
  "truncated": false
}`

func schemaParityInput(t *testing.T, doc *client.DatasetContract, path string, files ...FileSource) Input {
	t.Helper()
	return Input{
		Contract: doc,
		ContractRef: client.ContractRef{
			Name: doc.Name, Version: 1, Hash: strings.Repeat("a", 64),
		},
		Revision: client.DatasetRevisionRef{
			Repo: "parity", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master",
		},
		PathGlob:       path,
		EvaluationTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Files:          files,
	}
}

func compactSchemaParityGolden(t *testing.T, raw string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(raw)); err != nil {
		t.Fatalf("compact golden: %v", err)
	}
	return b.String()
}

func TestEvaluateSchemaValidationDiagnosticsParity(t *testing.T) {
	doc := mustContract(t, schemaParityContract)
	report := Evaluate(schemaParityInput(t, doc, "/*.csv",
		fileSource("parity.csv", strings.Join([]string{
			"id,name,parent_id,code,region,score,state,extra",
			"1,alpha,,A,x,1.5,active,zzz",
			"2,beta,99,B,y,notfloat,paused,zz",
			",bad,,A,x,,active,zz",
			"3,,,A,x,,active,zz",
			"4,gamma,,C,z,,bogus,zz",
			"5,delta,,A,x,,active,zz",
			"6,echo,99,D,w,,active,zz",
			"1,zeta,,E,v,,active,zz",
		}, "\n")+"\n"),
		fileSource("missing.csv", "id,parent_id,code,region,score,state\n7,,F,u,,active\n")))
	if report.Outcome != "fail" {
		t.Fatalf("outcome = %q", report.Outcome)
	}
	got, err := json.Marshal(report.Findings)
	if err != nil {
		t.Fatal(err)
	}
	want := compactSchemaParityGolden(t, schemaParityDiagnosticsGolden)
	if string(got) != want {
		t.Fatalf("schema diagnostics drifted:\n got: %s\nwant: %s", got, want)
	}
}

func TestEvaluateSchemaValidationGoldenParity(t *testing.T) {
	doc := mustContract(t, `{
	  "apiVersion": "sandman.contracts/v1",
	  "kind": "DatasetContract",
	  "name": "parity",
	  "format": {"type": "csv"},
	  "schema": {
	    "fields": [
	      {"name": "id", "type": "int64"},
	      {"name": "name", "type": "string"},
	      {"name": "score", "type": "float64", "required": false, "nullable": true}
	    ],
	    "primaryKey": ["id"]
	  },
	  "compatibility": {"mode": "none"},
	  "expectations": {"recordCount": {"min": 1, "max": 10}}
	}`)
	in := schemaParityInput(t, doc, "/*.csv",
		fileSource("b.csv", "id,name,score\n2,beta,\n"),
		fileSource("a.csv", "id,name,score\n1,alpha,1.5\n"))
	options := ""
	if !in.EvaluationTime.IsZero() {
		options = "evaluationTime=" + in.EvaluationTime.UTC().Format(time.RFC3339Nano)
	}
	want := strings.Replace(compactSchemaParityGolden(t, schemaParityReportGolden), "__EVALUATION_KEY__",
		EvaluationKey(KeyInput{
			ContractHash:   in.ContractRef.Hash,
			RevisionCommit: in.Revision.Commit,
			PathGlob:       in.PathGlob,
			Baseline:       "none",
			Options:        options,
		}), 1)
	for i := range 16 {
		got, err := json.Marshal(Evaluate(in))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("run %d report drifted:\n got: %s\nwant: %s", i, got, want)
		}
	}
}
