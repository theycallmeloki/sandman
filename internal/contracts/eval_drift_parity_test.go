package contracts

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const driftParityContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "drift-parity",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "category", "type": "string", "required": false, "nullable": true},
      {"name": "amount", "type": "float64", "required": false, "nullable": true}
    ],
    "primaryKey": ["id"],
    "allowExtraFields": true
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "drift": {
      "enabled": true,
      "baseline": "previous-revision",
      "schema": {"enabled": true, "maxSeverity": "warning"},
      "distribution": {
        "enabled": true,
        "maxNullRatioDelta": 0.1,
        "maxDistinctRatioDelta": 0.1,
        "maxMeanShiftRatio": 0.2,
        "maxPSI": 0.1,
        "categoricalFields": ["category"],
        "numericFields": ["amount"]
      }
    }
  }
}`

const driftParityReportGolden = `{
  "schemaVersion": 1,
  "contract": {
    "name": "drift-parity",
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
  "pathGlob": "/*.jsonl",
  "baseline": {
    "kind": "revision",
    "revision": {
      "repo": "parity",
      "ref": "c000000000000000",
      "kind": "commit",
      "commit": "c000000000000000",
      "branch": "master"
    }
  },
  "evaluatedAt": "2026-01-02T03:04:05Z",
  "evaluationKey": "__EVALUATION_KEY__",
  "outcome": "warn",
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
      "status": "warning",
      "required": false,
      "findings": 9,
      "summary": "drift warning (findings=9)"
    }
  ],
  "findings": [
    {
      "code": "drift_distinct_ratio_changed",
      "kind": "drift",
      "severity": "warning",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" distinct ratio changed by 0.1667 (threshold 0.1000)",
      "expected": 0.5,
      "actual": 0.3333333333333333,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "distinctRatio",
        "baselineValue": 0.5,
        "observedValue": 0.3333333333333333,
        "threshold": 0.1
      }
    },
    {
      "code": "drift_distribution_shift",
      "kind": "drift",
      "severity": "warning",
      "subject": "amount",
      "field": "amount",
      "message": "field \"amount\" numeric distribution shifted (PSI 27.6310 \u003e 0.1000)",
      "actual": 27.631023115927544,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "psi",
        "observedValue": 27.631023115927544,
        "threshold": 0.1
      }
    },
    {
      "code": "drift_distribution_shift",
      "kind": "drift",
      "severity": "warning",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" categorical distribution shifted (PSI 4.4700 \u003e 0.1000)",
      "actual": 4.4700156499516615,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "psi",
        "observedValue": 4.4700156499516615,
        "threshold": 0.1
      }
    },
    {
      "code": "drift_mean_shift",
      "kind": "drift",
      "severity": "warning",
      "subject": "amount",
      "field": "amount",
      "message": "field \"amount\" mean shifted by ratio 9.0000 (threshold 0.2000)",
      "expected": 10,
      "actual": 100,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "meanShiftRatio",
        "baselineValue": 10,
        "observedValue": 100,
        "threshold": 0.2
      }
    },
    {
      "code": "drift_null_ratio_changed",
      "kind": "drift",
      "severity": "warning",
      "subject": "amount",
      "field": "amount",
      "message": "field \"amount\" null ratio changed by 0.3333 (threshold 0.1000)",
      "expected": 0,
      "actual": 0.3333333333333333,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "nullRatio",
        "baselineValue": 0,
        "observedValue": 0.3333333333333333,
        "threshold": 0.1
      }
    },
    {
      "code": "drift_null_ratio_changed",
      "kind": "drift",
      "severity": "warning",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" null ratio changed by 0.5000 (threshold 0.1000)",
      "expected": 0,
      "actual": 0.5,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "nullRatio",
        "baselineValue": 0,
        "observedValue": 0.5,
        "threshold": 0.1
      }
    },
    {
      "code": "drift_schema_added_field",
      "kind": "drift",
      "severity": "warning",
      "subject": "region",
      "field": "region",
      "message": "field \"region\" was added compared with baseline",
      "actual": "string"
    },
    {
      "code": "drift_schema_removed_field",
      "kind": "drift",
      "severity": "warning",
      "subject": "legacy",
      "field": "legacy",
      "message": "field \"legacy\" was removed compared with baseline",
      "expected": "string"
    },
    {
      "code": "drift_schema_type_changed",
      "kind": "drift",
      "severity": "warning",
      "subject": "note",
      "field": "note",
      "message": "field \"note\" type changed from string to int64 compared with baseline",
      "expected": "string",
      "actual": "int64"
    }
  ],
  "metrics": [
    {
      "name": "distinctRatio",
      "kind": "delta",
      "field": "amount",
      "baseline": 0.16666666666666666,
      "current": 0.16666666666666666,
      "delta": 0,
      "threshold": 0.1,
      "status": "ok"
    },
    {
      "name": "distinctRatio",
      "kind": "delta",
      "field": "category",
      "baseline": 0.5,
      "current": 0.3333333333333333,
      "delta": 0.16666666666666669,
      "threshold": 0.1,
      "status": "warning"
    },
    {
      "name": "distinctRatio",
      "kind": "delta",
      "field": "id",
      "baseline": 1,
      "current": 1,
      "delta": 0,
      "threshold": 0.1,
      "status": "ok"
    },
    {
      "name": "distinctRatio",
      "kind": "delta",
      "field": "note",
      "baseline": 0.16666666666666666,
      "current": 0.16666666666666666,
      "delta": 0,
      "threshold": 0.1,
      "status": "ok"
    },
    {
      "name": "mean",
      "kind": "mean",
      "field": "amount",
      "baseline": 10,
      "current": 100,
      "delta": 9,
      "threshold": 0.2,
      "status": "warning"
    },
    {
      "name": "mean",
      "kind": "mean",
      "field": "id",
      "baseline": 3.5,
      "current": 3.5,
      "delta": 0,
      "threshold": 0.2,
      "status": "ok"
    },
    {
      "name": "nullRatio",
      "kind": "delta",
      "field": "amount",
      "baseline": 0,
      "current": 0.3333333333333333,
      "delta": 0.3333333333333333,
      "threshold": 0.1,
      "status": "warning"
    },
    {
      "name": "nullRatio",
      "kind": "delta",
      "field": "category",
      "baseline": 0,
      "current": 0.5,
      "delta": 0.5,
      "threshold": 0.1,
      "status": "warning"
    },
    {
      "name": "nullRatio",
      "kind": "delta",
      "field": "id",
      "baseline": 0,
      "current": 0,
      "delta": 0,
      "threshold": 0.1,
      "status": "ok"
    },
    {
      "name": "nullRatio",
      "kind": "delta",
      "field": "note",
      "baseline": 0,
      "current": 0,
      "delta": 0,
      "threshold": 0.1,
      "status": "ok"
    },
    {
      "name": "psi",
      "kind": "psi",
      "field": "amount",
      "delta": 27.631023115927544,
      "threshold": 0.1,
      "status": "warning"
    },
    {
      "name": "psi",
      "kind": "psi",
      "field": "category",
      "delta": 4.4700156499516615,
      "threshold": 0.1,
      "status": "warning"
    }
  ],
  "profile": {
    "files": 1,
    "records": 6,
    "bytes": 365,
    "fields": [
      {
        "name": "id",
        "present": true,
        "observedType": "int64",
        "nullRatio": 0,
        "distinctCount": 6,
        "minimum": 1,
        "maximum": 6,
        "mean": 3.5
      },
      {
        "name": "category",
        "present": true,
        "observedType": "string",
        "nullCount": 3,
        "nullRatio": 0.5,
        "distinctCount": 2
      },
      {
        "name": "amount",
        "present": true,
        "observedType": "int64",
        "nullCount": 2,
        "nullRatio": 0.3333333333333333,
        "distinctCount": 1,
        "minimum": 100,
        "maximum": 100,
        "mean": 100
      },
      {
        "name": "note",
        "present": true,
        "observedType": "int64",
        "nullRatio": 0,
        "distinctCount": 1,
        "minimum": 1,
        "maximum": 1,
        "mean": 1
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

func driftParityFiles() []FileSource {
	return []FileSource{fileSource("current.jsonl", strings.Join([]string{
		`{"id":1,"category":"A","amount":100,"region":"us","note":1}`,
		`{"id":2,"category":"A","amount":100,"region":"us","note":1}`,
		`{"id":3,"category":null,"amount":100,"region":"us","note":1}`,
		`{"id":4,"category":null,"amount":null,"region":"us","note":1}`,
		`{"id":5,"category":null,"amount":null,"region":"us","note":1}`,
		`{"id":6,"category":"B","amount":100,"region":"us","note":1}`,
	}, "\n")+"\n")}
}

func driftParityInput(doc *client.DatasetContract, files ...FileSource) Input {
	return Input{
		Contract:       doc,
		ContractRef:    client.ContractRef{Name: doc.Name, Version: 2, Hash: strings.Repeat("b", 64)},
		Revision:       client.DatasetRevisionRef{Repo: "parity", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"},
		PathGlob:       "/*.jsonl",
		EvaluationTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Files:          files,
	}
}

func compactDriftParityGolden(t *testing.T, raw string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(raw)); err != nil {
		t.Fatalf("compact golden: %v", err)
	}
	return b.String()
}

func TestEvaluateDriftParityGolden(t *testing.T) {
	doc := mustContract(t, driftParityContract)
	in := driftParityInput(doc, driftParityFiles()...)
	in.BaselineRevision = &BaselineRevision{
		Revision: client.DatasetRevisionRef{Repo: "parity", Ref: "c000000000000000", Kind: "commit", Commit: "c000000000000000", Branch: "master"},
		Files: []FileSource{fileSource("base.jsonl", strings.Join([]string{
			`{"id":1,"category":"A","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":2,"category":"A","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":3,"category":"B","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":4,"category":"B","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":5,"category":"C","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":6,"category":"C","amount":10,"legacy":"x","note":"alpha"}`,
		}, "\n")+"\n")},
	}
	report := Evaluate(in)
	if report.Outcome != "warn" {
		t.Fatalf("outcome = %q, findings=%+v", report.Outcome, report.Findings)
	}
	var driftCheck client.ContractCheckResult
	for _, c := range report.Checks {
		if c.Kind == "drift" {
			driftCheck = c
		}
	}
	if driftCheck.Status != "warning" || driftCheck.Findings != 9 {
		t.Fatalf("drift check = %+v", driftCheck)
	}
	options := "evaluationTime=" + in.EvaluationTime.UTC().Format(time.RFC3339Nano)
	want := strings.Replace(compactDriftParityGolden(t, driftParityReportGolden), "__EVALUATION_KEY__",
		EvaluationKey(KeyInput{
			ContractHash:   in.ContractRef.Hash,
			RevisionCommit: in.Revision.Commit,
			PathGlob:       in.PathGlob,
			Baseline:       "revision:parity@" + in.BaselineRevision.Revision.Commit,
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

func TestEvaluateDriftMissingBaselineAndPolicyParity(t *testing.T) {
	doc := mustContract(t, driftParityContract)
	r := Evaluate(driftParityInput(doc, driftParityFiles()...))
	if r.Outcome != "warn" || r.Complete || r.Truncated {
		t.Fatalf("missing baseline report: outcome=%s complete=%t truncated=%t", r.Outcome, r.Complete, r.Truncated)
	}
	if got := driftCheckStatus(r); got != "warning" {
		t.Fatalf("drift status = %q", got)
	}
	sawGap := false
	for _, g := range r.Gaps {
		if g.Code == "baseline_unavailable" && g.Subject == "revision" {
			sawGap = true
		}
	}
	if !sawGap {
		t.Fatalf("missing baseline gap: %+v", r.Gaps)
	}
	sawFinding := false
	for _, f := range r.Findings {
		if f.Code == "drift_baseline_unavailable" && f.Kind == "drift" && f.Severity == "warning" &&
			f.Subject == "baseline" && f.Expected == "previous-revision" && f.Actual == nil {
			sawFinding = true
		}
	}
	if !sawFinding {
		t.Fatalf("missing baseline unavailable finding: %+v", r.Findings)
	}

	requiredDoc := cloneContract(t, doc)
	requiredDoc.Quality = &client.ContractQuality{Required: []string{"drift"}}
	required := Evaluate(driftParityInput(requiredDoc, driftParityFiles()...))
	if required.Outcome != "unavailable" || driftCheckStatus(required) != "unavailable" {
		t.Fatalf("required drift missing baseline: outcome=%s status=%q", required.Outcome, driftCheckStatus(required))
	}

	disabled := false
	disabledDoc := cloneContract(t, doc)
	disabledDoc.Expectations.Drift.Enabled = &disabled
	skipped := Evaluate(driftParityInput(disabledDoc, driftParityFiles()...))
	if skipped.Outcome != "pass" || driftCheckStatus(skipped) != "skipped" || !skipped.Complete {
		t.Fatalf("disabled drift: outcome=%s status=%q complete=%t", skipped.Outcome, driftCheckStatus(skipped), skipped.Complete)
	}
	if len(skipped.Findings) != 0 || len(skipped.Gaps) != 0 {
		t.Fatalf("disabled drift emitted findings/gaps: %+v %+v", skipped.Findings, skipped.Gaps)
	}

	noneDoc := cloneContract(t, doc)
	noneDoc.Expectations.Drift.Baseline = "none"
	none := Evaluate(driftParityInput(noneDoc, driftParityFiles()...))
	if none.Outcome != "pass" || driftCheckStatus(none) != "skipped" || !none.Complete {
		t.Fatalf("baseline none drift: outcome=%s status=%q complete=%t", none.Outcome, driftCheckStatus(none), none.Complete)
	}
}

func driftCheckStatus(r client.ContractReport) string {
	for _, c := range r.Checks {
		if c.Kind == "drift" {
			return c.Status
		}
	}
	return ""
}
