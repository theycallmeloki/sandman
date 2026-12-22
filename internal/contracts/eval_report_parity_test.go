package contracts

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const reportParityCompatBaseContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "compat-parity",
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
  "expectations": {"recordCount": {"min": 1, "max": 10}}
}`

const reportParityCompatCurrentContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "compat-parity",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "region", "type": "string"}
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {"recordCount": {"min": 1, "max": 10}}
}`

const reportParityUnavailableGolden = `{
  "schemaVersion": 1,
  "contract": {
    "name": "missing",
    "version": 1,
    "hash": "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
  },
  "revision": {
    "repo": "parity",
    "ref": "master",
    "kind": "branch",
    "commit": "c111111111111111",
    "branch": "master"
  },
  "pathGlob": "/*.jsonl",
  "baseline": null,
  "evaluatedAt": "2026-01-02T03:04:05Z",
  "outcome": "unavailable",
  "checks": [],
  "findings": [],
  "metrics": [],
  "gaps": [
    {
      "code": "evaluator_unavailable",
      "subject": "contract",
      "message": "contract document is unavailable"
    }
  ],
  "complete": false,
  "truncated": false
}`

const reportParityCompatGolden = `{
  "schemaVersion": 1,
  "contract": {
    "name": "compat-parity",
    "version": 2,
    "hash": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  },
  "revision": {
    "repo": "parity",
    "ref": "master",
    "kind": "branch",
    "commit": "c111111111111111",
    "branch": "master"
  },
  "pathGlob": "/*.csv",
  "baseline": {
    "kind": "contract",
    "contract": {
      "name": "compat-parity",
      "version": 1,
      "hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
    }
  },
  "evaluatedAt": "2026-01-02T03:04:05Z",
  "evaluationKey": "__EVALUATION_KEY__",
  "outcome": "fail",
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
      "status": "failed",
      "required": true,
      "findings": 1,
      "summary": "compatibility failed (findings=1)"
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
  "findings": [
    {
      "code": "compatibility_breaking",
      "kind": "compatibility",
      "severity": "breaking",
      "subject": "region",
      "field": "region",
      "message": "field \"region\" was added and is not allowed by backward compatibility",
      "actual": "region"
    }
  ],
  "metrics": [],
  "profile": {
    "files": 1,
    "records": 1,
    "bytes": 36,
    "fields": [
      {
        "name": "id",
        "present": true,
        "observedType": "int64",
        "nullRatio": 0,
        "distinctCount": 1,
        "minimum": 1,
        "maximum": 1,
        "mean": 1
      },
      {
        "name": "name",
        "present": true,
        "observedType": "string",
        "nullRatio": 0,
        "distinctCount": 1
      },
      {
        "name": "score",
        "present": true,
        "observedType": "float64",
        "nullRatio": 0,
        "distinctCount": 1,
        "minimum": 1.5,
        "maximum": 1.5,
        "mean": 1.5
      },
      {
        "name": "region",
        "present": true,
        "observedType": "string",
        "nullRatio": 0,
        "distinctCount": 1
      }
    ],
    "truncated": false
  },
  "gaps": [],
  "complete": true,
  "truncated": false
}`

func compactReportParityGolden(t *testing.T, raw string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(raw)); err != nil {
		t.Fatalf("compact golden: %v", err)
	}
	return b.String()
}

func reportParityCompatInput(t *testing.T) Input {
	t.Helper()
	base := mustContract(t, reportParityCompatBaseContract)
	cur := mustContract(t, reportParityCompatCurrentContract)
	in := driftParityInput(cur, fileSource("data.csv", "id,name,score,region\n1,alpha,1.5,us\n"))
	in.PathGlob = "/*.csv"
	in.BaselineContract = base
	in.BaselineContractRef = &client.ContractRef{Name: base.Name, Version: 1, Hash: strings.Repeat("a", 64)}
	in.BaselineContractExplicit = true
	return in
}

func TestEvaluateUnavailableReportGoldenParity(t *testing.T) {
	in := Input{
		ContractRef:    client.ContractRef{Name: "missing", Version: 1, Hash: strings.Repeat("c", 64)},
		Revision:       client.DatasetRevisionRef{Repo: "parity", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"},
		PathGlob:       "/*.jsonl",
		EvaluationTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	report := Evaluate(in)
	if report.Outcome != "unavailable" || len(report.Gaps) != 1 ||
		report.Gaps[0].Code != "evaluator_unavailable" || report.Checks == nil ||
		report.Findings == nil || report.Metrics == nil || report.Complete || report.Truncated {
		t.Fatalf("unavailable report = %+v", report)
	}
	want := compactReportParityGolden(t, reportParityUnavailableGolden)
	for i := range 16 {
		got, err := json.Marshal(Evaluate(in))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("run %d unavailable report drifted:\n got: %s\nwant: %s", i, got, want)
		}
	}
}

func TestEvaluateCompatibilityReportGoldenParity(t *testing.T) {
	in := reportParityCompatInput(t)
	report := Evaluate(in)
	if report.Outcome != "fail" || compatibilityStatus(report) != "failed" ||
		report.Baseline == nil || report.Baseline.Kind != "contract" ||
		report.Baseline.Contract == nil || report.Baseline.Contract.Version != 1 {
		t.Fatalf("compatibility report = %+v", report)
	}
	options := "evaluationTime=" + in.EvaluationTime.UTC().Format(time.RFC3339Nano)
	want := strings.Replace(compactReportParityGolden(t, reportParityCompatGolden), "__EVALUATION_KEY__",
		EvaluationKey(KeyInput{
			ContractHash:   in.ContractRef.Hash,
			RevisionCommit: in.Revision.Commit,
			PathGlob:       in.PathGlob,
			Baseline:       "none|contract:" + in.BaselineContractRef.Name + "@1:" + in.BaselineContractRef.Hash,
			Options:        options,
		}), 1)
	for i := range 16 {
		got, err := json.Marshal(Evaluate(in))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("run %d compatibility report drifted:\n got: %s\nwant: %s", i, got, want)
		}
	}
}

func TestEvaluateNonRequiredFailureDowngradeParity(t *testing.T) {
	in := reportParityCompatInput(t)
	in.Contract.Quality = &client.ContractQuality{Required: []string{"format", "schema", "expectations"}}
	report := Evaluate(in)
	if report.Outcome != "warn" {
		t.Fatalf("outcome = %q, findings=%+v", report.Outcome, report.Findings)
	}
	var compat client.ContractCheckResult
	for _, c := range report.Checks {
		if c.Kind == "compatibility" {
			compat = c
		}
	}
	if compat.Required || compat.Status != "warning" || compat.Findings != 1 {
		t.Fatalf("compatibility check = %+v", compat)
	}
	if len(report.Findings) != 1 || report.Findings[0].Code != "compatibility_breaking" ||
		report.Findings[0].Severity != "breaking" {
		t.Fatalf("compatibility findings = %+v", report.Findings)
	}
}
