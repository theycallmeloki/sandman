package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const statsDistributionParityContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "stats-distribution",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "category", "type": "string", "required": false, "nullable": true},
      {"name": "score", "type": "float64", "required": false, "nullable": true}
    ]
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "maxNullRatio": 0.15,
    "maxDuplicateRatio": 0.1,
    "maxRowReduction": 0.2,
    "fieldExpectations": {
      "category": {"maxNullRatio": 0.2, "maxDuplicateRatio": 0.3},
      "score": {"minimum": 0, "maximum": 20}
    },
    "distribution": {
      "sampleSize": 4,
      "numericFields": ["score"],
      "categoricalFields": ["category"],
      "maxNullRatioDelta": 0.1,
      "maxDistinctRatioDelta": 0.2,
      "maxMeanShiftRatio": 0.25,
      "maxPSI": 0.1,
      "maxAddedCategories": 0,
      "maxRemovedCategories": 0,
      "maxCategoryShareDelta": 0.1
    }
  }
}`

const statsDistributionParityGolden = `{
  "schemaVersion": 1,
  "contract": {
    "name": "stats-distribution",
    "version": 1,
    "hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  },
  "revision": {
    "repo": "ds",
    "ref": "master",
    "kind": "branch",
    "commit": "c111111111111111",
    "branch": "master"
  },
  "pathGlob": "/*.jsonl",
  "baseline": {
    "kind": "revision",
    "revision": {
      "repo": "ds",
      "ref": "c000000000000000",
      "kind": "commit",
      "commit": "c000000000000000",
      "branch": "master"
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
      "status": "skipped",
      "required": true,
      "findings": 0,
      "summary": "compatibility skipped (findings=0)"
    },
    {
      "kind": "expectations",
      "status": "failed",
      "required": true,
      "findings": 17,
      "summary": "expectations failed (findings=17)"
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
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" added 1 categories compared with baseline (max 0): [C]",
      "expected": 0,
      "actual": 1,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "addedCategories",
        "observedValue": 1,
        "threshold": 0,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" categorical distribution shifted (PSI 10.8481 \u003e 0.1000)",
      "expected": 0.1,
      "actual": 10.848096707207162,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "psi",
        "observedValue": 10.848096707207162,
        "threshold": 0.1,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" category share changed by 0.5000 (threshold 0.1000)",
      "expected": 0.1,
      "actual": 0.5,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "categoryShareDelta",
        "observedValue": 0.5,
        "threshold": 0.1,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" duplicate ratio 0.3333 exceeds maxDuplicateRatio 0.3000",
      "expected": 0.3,
      "actual": 0.3333333333333333,
      "evidence": {
        "metric": "duplicateRatio",
        "observedValue": 0.3333333333333333,
        "threshold": 0.3
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" null ratio 0.2500 exceeds maxNullRatio 0.2000",
      "expected": 0.2,
      "actual": 0.25
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" null ratio changed by 0.2500 (threshold 0.1000)",
      "expected": 0.1,
      "actual": 0.25,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "nullRatio",
        "baselineValue": 0,
        "observedValue": 0.25,
        "threshold": 0.1,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "category",
      "field": "category",
      "message": "field \"category\" removed 1 categories compared with baseline (max 0): [B]",
      "expected": 0,
      "actual": 1,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "removedCategories",
        "observedValue": 1,
        "threshold": 0,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "id",
      "field": "id",
      "message": "field \"id\" distinct ratio changed by 0.2500 (threshold 0.2000)",
      "expected": 0.2,
      "actual": 0.25,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "distinctRatio",
        "baselineValue": 1,
        "observedValue": 0.75,
        "threshold": 0.2,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "id",
      "field": "id",
      "message": "field \"id\" mean shifted by ratio 1.5000 (threshold 0.2500)",
      "expected": 0.25,
      "actual": 1.5,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "meanShiftRatio",
        "baselineValue": 2.5,
        "observedValue": 6.25,
        "threshold": 0.25,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "id",
      "field": "id",
      "message": "field \"id\" numeric distribution shifted (PSI 25.2050 \u003e 0.1000)",
      "expected": 0.1,
      "actual": 25.205012983955736,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "psi",
        "observedValue": 25.205012983955736,
        "threshold": 0.1,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "maxDuplicateRatio",
      "message": "duplicate row ratio 0.2500 exceeds maxDuplicateRatio 0.1000",
      "expected": 0.1,
      "actual": 0.25,
      "evidence": {
        "metric": "duplicateRatio",
        "observedValue": 0.25,
        "threshold": 0.1,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "maxNullRatio",
      "message": "null ratio 0.1667 exceeds maxNullRatio 0.1500",
      "expected": 0.15,
      "actual": 0.16666666666666666,
      "evidence": {
        "metric": "nullRatio",
        "observedValue": 0.16666666666666666,
        "threshold": 0.15,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "score",
      "field": "score",
      "message": "field \"score\" distinct ratio changed by 0.5000 (threshold 0.2000)",
      "expected": 0.2,
      "actual": 0.5,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "distinctRatio",
        "baselineValue": 1,
        "observedValue": 0.5,
        "threshold": 0.2,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "score",
      "field": "score",
      "message": "field \"score\" maximum 25 exceeds 20",
      "expected": 20,
      "actual": 25
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "score",
      "field": "score",
      "message": "field \"score\" mean shifted by ratio 0.3733 (threshold 0.2500)",
      "expected": 0.25,
      "actual": 0.37333333333333335,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "meanShiftRatio",
        "baselineValue": 25,
        "observedValue": 15.666666666666666,
        "threshold": 0.25,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "score",
      "field": "score",
      "message": "field \"score\" null ratio changed by 0.2500 (threshold 0.1000)",
      "expected": 0.1,
      "actual": 0.25,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "nullRatio",
        "baselineValue": 0,
        "observedValue": 0.25,
        "threshold": 0.1,
        "sampleSize": 4
      }
    },
    {
      "code": "expectation_failed",
      "kind": "expectation",
      "severity": "breaking",
      "subject": "score",
      "field": "score",
      "message": "field \"score\" numeric distribution shifted (PSI 13.9696 \u003e 0.1000)",
      "expected": 0.1,
      "actual": 13.969560051148925,
      "evidence": {
        "baselineCommit": "c000000000000000",
        "metric": "psi",
        "observedValue": 13.969560051148925,
        "threshold": 0.1,
        "sampleSize": 4
      }
    }
  ],
  "metrics": [
    {
      "name": "addedCategories",
      "kind": "count",
      "field": "category",
      "current": 1,
      "threshold": 0,
      "status": "breaking"
    },
    {
      "name": "categoryShareDelta",
      "kind": "delta",
      "field": "category",
      "delta": 0.5,
      "threshold": 0.1,
      "status": "breaking"
    },
    {
      "name": "distinctRatio",
      "kind": "delta",
      "field": "category",
      "baseline": 0.5,
      "current": 0.5,
      "delta": 0,
      "threshold": 0.2,
      "status": "ok"
    },
    {
      "name": "distinctRatio",
      "kind": "delta",
      "field": "id",
      "baseline": 1,
      "current": 0.75,
      "delta": 0.25,
      "threshold": 0.2,
      "status": "breaking"
    },
    {
      "name": "distinctRatio",
      "kind": "delta",
      "field": "score",
      "baseline": 1,
      "current": 0.5,
      "delta": 0.5,
      "threshold": 0.2,
      "status": "breaking"
    },
    {
      "name": "duplicateRatio",
      "kind": "ratio",
      "current": 0.25,
      "threshold": 0.1,
      "status": "breaking"
    },
    {
      "name": "mean",
      "kind": "mean",
      "field": "id",
      "baseline": 2.5,
      "current": 6.25,
      "delta": 1.5,
      "threshold": 0.25,
      "status": "breaking"
    },
    {
      "name": "mean",
      "kind": "mean",
      "field": "score",
      "baseline": 25,
      "current": 15.666666666666666,
      "delta": 0.37333333333333335,
      "threshold": 0.25,
      "status": "breaking"
    },
    {
      "name": "nullRatio",
      "kind": "ratio",
      "current": 0.16666666666666666,
      "threshold": 0.15,
      "status": "breaking"
    },
    {
      "name": "nullRatio",
      "kind": "delta",
      "field": "category",
      "baseline": 0,
      "current": 0.25,
      "delta": 0.25,
      "threshold": 0.1,
      "status": "breaking"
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
      "field": "score",
      "baseline": 0,
      "current": 0.25,
      "delta": 0.25,
      "threshold": 0.1,
      "status": "breaking"
    },
    {
      "name": "psi",
      "kind": "psi",
      "field": "category",
      "delta": 10.848096707207162,
      "threshold": 0.1,
      "status": "breaking"
    },
    {
      "name": "psi",
      "kind": "psi",
      "field": "id",
      "delta": 25.205012983955736,
      "threshold": 0.1,
      "status": "breaking"
    },
    {
      "name": "psi",
      "kind": "psi",
      "field": "score",
      "delta": 13.969560051148925,
      "threshold": 0.1,
      "status": "breaking"
    },
    {
      "name": "removedCategories",
      "kind": "count",
      "field": "category",
      "current": 1,
      "threshold": 0,
      "status": "breaking"
    },
    {
      "name": "rowReduction",
      "kind": "ratio",
      "baseline": 4,
      "current": 4,
      "delta": 0,
      "threshold": 0.2,
      "status": "ok"
    }
  ],
  "profile": {
    "files": 1,
    "records": 4,
    "bytes": 143,
    "fields": [
      {
        "name": "id",
        "present": true,
        "observedType": "int64",
        "nullRatio": 0,
        "distinctCount": 3,
        "minimum": 5,
        "maximum": 8,
        "mean": 6.25
      },
      {
        "name": "category",
        "present": true,
        "observedType": "string",
        "nullCount": 1,
        "nullRatio": 0.25,
        "distinctCount": 2
      },
      {
        "name": "score",
        "present": true,
        "observedType": "int64",
        "nullCount": 1,
        "nullRatio": 0.25,
        "distinctCount": 2,
        "minimum": 11,
        "maximum": 25,
        "mean": 15.666666666666666
      }
    ],
    "truncated": false
  },
  "gaps": [],
  "complete": true,
  "truncated": false
}`

const statsModelParityContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "stats-model",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "label", "type": "string", "required": false, "nullable": true},
      {"name": "prediction", "type": "string", "required": false, "nullable": true},
      {"name": "vec", "type": {"type": "list", "element": "float64"}, "required": false, "nullable": true},
      {"name": "ts", "type": {"type": "timestamp", "unit": "micros", "timezone": "UTC"}, "required": false, "nullable": true}
    ]
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "embedding": {"field": "vec", "dimensionality": 2},
    "modelEvaluation": {
      "expectedField": "label",
      "predictedField": "prediction",
      "minAccuracy": 0.9,
      "minPrecision": 0.9,
      "minRecall": 0.9,
      "minF1": 0.9,
      "maxRegression": 0.1
    },
    "freshness": {
      "field": "ts",
      "maxAge": "24h",
      "relativeTo": "evaluationTime",
      "maxFutureSkew": "1h"
    }
  }
}`

const statsModelParityFindingsGolden = `[
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "modelEvaluation",
    "field": "accuracy",
    "message": "model evaluation accuracy regressed by 0.2500 from baseline 0.7500 (maxRegression 0.1000)",
    "expected": 0.1,
    "actual": 0.25,
    "evidence": {
      "baselineCommit": "c000000000000000",
      "metric": "modelEvaluation.accuracy",
      "baselineValue": 0.75,
      "observedValue": 0.5,
      "threshold": 0.1,
      "sampleSize": 4
    }
  },
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "modelEvaluation",
    "field": "f1",
    "message": "model evaluation f1 regressed by 0.3333 from baseline 0.7778 (maxRegression 0.1000)",
    "expected": 0.1,
    "actual": 0.33333333333333326,
    "evidence": {
      "baselineCommit": "c000000000000000",
      "metric": "modelEvaluation.f1",
      "baselineValue": 0.7777777777777777,
      "observedValue": 0.4444444444444444,
      "threshold": 0.1,
      "sampleSize": 4
    }
  },
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "modelEvaluation",
    "field": "precision",
    "message": "model evaluation precision regressed by 0.3333 from baseline 0.8333 (maxRegression 0.1000)",
    "expected": 0.1,
    "actual": 0.33333333333333337,
    "evidence": {
      "baselineCommit": "c000000000000000",
      "metric": "modelEvaluation.precision",
      "baselineValue": 0.8333333333333334,
      "observedValue": 0.5,
      "threshold": 0.1,
      "sampleSize": 4
    }
  },
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "modelEvaluation",
    "field": "recall",
    "message": "model evaluation recall regressed by 0.3333 from baseline 0.8333 (maxRegression 0.1000)",
    "expected": 0.1,
    "actual": 0.33333333333333337,
    "evidence": {
      "baselineCommit": "c000000000000000",
      "metric": "modelEvaluation.recall",
      "baselineValue": 0.8333333333333334,
      "observedValue": 0.5,
      "threshold": 0.1,
      "sampleSize": 4
    }
  },
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "modelEvaluation.accuracy",
    "field": "accuracy",
    "message": "model evaluation accuracy 0.5000 is below minAccuracy 0.9000",
    "expected": 0.9,
    "actual": 0.5,
    "evidence": {
      "metric": "modelEvaluation.accuracy",
      "observedValue": 0.5,
      "threshold": 0.9,
      "sampleSize": 4
    }
  },
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "modelEvaluation.f1",
    "field": "f1",
    "message": "model evaluation f1 0.4444 is below minF1 0.9000",
    "expected": 0.9,
    "actual": 0.4444444444444444,
    "evidence": {
      "metric": "modelEvaluation.f1",
      "observedValue": 0.4444444444444444,
      "threshold": 0.9,
      "sampleSize": 4
    }
  },
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "modelEvaluation.precision",
    "field": "precision",
    "message": "model evaluation precision 0.5000 is below minPrecision 0.9000",
    "expected": 0.9,
    "actual": 0.5,
    "evidence": {
      "metric": "modelEvaluation.precision",
      "observedValue": 0.5,
      "threshold": 0.9,
      "sampleSize": 4
    }
  },
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "modelEvaluation.recall",
    "field": "recall",
    "message": "model evaluation recall 0.5000 is below minRecall 0.9000",
    "expected": 0.9,
    "actual": 0.5,
    "evidence": {
      "metric": "modelEvaluation.recall",
      "observedValue": 0.5,
      "threshold": 0.9,
      "sampleSize": 4
    }
  },
  {
    "code": "expectation_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "vec",
    "field": "vec",
    "path": "current.jsonl",
    "message": "field \"vec\" embedding dimensionality 3 does not match expected 2",
    "expected": 2,
    "actual": 3,
    "evidence": {
      "metric": "embeddingDimensionality",
      "observedValue": 3,
      "threshold": 2,
      "sampleSize": 1
    }
  },
  {
    "code": "expectation_freshness_failed",
    "kind": "expectation",
    "severity": "breaking",
    "subject": "ts",
    "field": "ts",
    "message": "field \"ts\" is newer than evaluation reference by more than maxFutureSkew",
    "expected": "1h0m0s",
    "actual": "817h1m1s"
  }
]`

const statsFreshnessBoundaryContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "stats-freshness",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "ts", "type": {"type": "timestamp", "unit": "micros", "timezone": "UTC"}, "required": false, "nullable": true}
    ]
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "freshness": {
      "field": "ts",
      "maxAge": "24h",
      "relativeTo": "commitTime",
      "maxFutureSkew": "1h"
    }
  }
}`

func statsParityInput(t *testing.T, doc *client.DatasetContract, files ...FileSource) Input {
	t.Helper()
	in := schemaParityInput(t, doc, "/*.jsonl", files...)
	in.Revision = client.DatasetRevisionRef{Repo: "ds", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"}
	return in
}

func statsBaseline(files ...FileSource) *BaselineRevision {
	return &BaselineRevision{
		Revision: client.DatasetRevisionRef{Repo: "ds", Ref: "c000000000000000", Kind: "commit", Commit: "c000000000000000", Branch: "master"},
		Files:    files,
	}
}

func compactStatsParityGolden(t *testing.T, raw string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(raw)); err != nil {
		t.Fatalf("compact golden: %v", err)
	}
	return b.String()
}

func TestEvaluateStatsDistributionParity(t *testing.T) {
	doc := mustContract(t, statsDistributionParityContract)
	in := statsParityInput(t, doc, fileSource("current.jsonl", strings.Join([]string{
		`{"id":5,"category":"A","score":11}`,
		`{"id":5,"category":"A","score":11}`,
		`{"id":7,"category":null,"score":null}`,
		`{"id":8,"category":"C","score":25}`,
	}, "\n")+"\n"))
	in.BaselineRevision = statsBaseline(
		fileSource("base-b.jsonl", strings.Join([]string{
			`{"id":3,"category":"B","score":30}`,
			`{"id":4,"category":"B","score":40}`,
		}, "\n")+"\n"),
		fileSource("base-a.jsonl", strings.Join([]string{
			`{"id":1,"category":"A","score":10}`,
			`{"id":2,"category":"A","score":20}`,
		}, "\n")+"\n"),
	)
	report := Evaluate(in)
	if report.Outcome != "fail" || expectationStatus(report) != "failed" {
		t.Fatalf("outcome=%s status=%s findings=%+v", report.Outcome, expectationStatus(report), report.Findings)
	}
	options := "evaluationTime=" + in.EvaluationTime.UTC().Format(time.RFC3339Nano)
	want := strings.Replace(compactStatsParityGolden(t, statsDistributionParityGolden), "__EVALUATION_KEY__",
		EvaluationKey(KeyInput{
			ContractHash:   in.ContractRef.Hash,
			RevisionCommit: in.Revision.Commit,
			PathGlob:       in.PathGlob,
			Baseline:       "revision:ds@" + in.BaselineRevision.Revision.Commit,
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

func TestEvaluateStatsModelEmbeddingFreshnessParity(t *testing.T) {
	doc := mustContract(t, statsModelParityContract)
	in := statsParityInput(t, doc, fileSource("current.jsonl", strings.Join([]string{
		`{"id":5,"label":"cat","prediction":"cat","vec":[1,2,3],"ts":"2026-02-02T12:00:00Z"}`,
		`{"id":6,"label":"dog","prediction":"bird","vec":[1,2],"ts":"2026-01-01T00:00:00Z"}`,
		`{"id":7,"label":"cat","prediction":"dog","vec":[1,2],"ts":"2026-02-01T00:00:00Z"}`,
		`{"id":8,"label":"bird","prediction":"bird","vec":[1,2],"ts":"2026-02-05T04:05:06Z"}`,
	}, "\n")+"\n"))
	in.BaselineRevision = statsBaseline(
		fileSource("base-b.jsonl", strings.Join([]string{
			`{"id":3,"label":"cat","prediction":"dog","vec":[1,2],"ts":"2026-02-01T00:00:00Z"}`,
			`{"id":4,"label":"bird","prediction":"bird","vec":[1,2],"ts":"2026-02-01T00:00:00Z"}`,
		}, "\n")+"\n"),
		fileSource("base-a.jsonl", strings.Join([]string{
			`{"id":1,"label":"cat","prediction":"cat","vec":[1,2],"ts":"2026-02-01T00:00:00Z"}`,
			`{"id":2,"label":"dog","prediction":"dog","vec":[1,2],"ts":"2026-02-01T00:00:00Z"}`,
		}, "\n")+"\n"),
	)
	report := Evaluate(in)
	if report.Outcome != "fail" || expectationStatus(report) != "failed" {
		t.Fatalf("outcome=%s status=%s findings=%+v", report.Outcome, expectationStatus(report), report.Findings)
	}
	want := compactStatsParityGolden(t, statsModelParityFindingsGolden)
	for i := range 16 {
		got, err := json.Marshal(Evaluate(in).Findings)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("run %d findings drifted:\n got: %s\nwant: %s", i, got, want)
		}
	}
}

func TestEvaluateStatsFreshnessBoundaryParity(t *testing.T) {
	doc := mustContract(t, statsFreshnessBoundaryContract)
	at := time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC)
	commitTime := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	run := func(rows string) client.ContractReport {
		t.Helper()
		in := statsParityInput(t, doc, fileSource("data.jsonl", rows))
		in.EvaluationTime = at
		in.CommitTime = commitTime
		return Evaluate(in)
	}
	for _, ts := range []string{
		"2026-02-02T04:05:06Z", // exactly 24h old: boundary passes
		"2026-02-03T05:05:06Z", // exactly 1h ahead: boundary passes
	} {
		r := run(`{"id":1,"ts":"` + ts + `"}` + "\n")
		if expectationStatus(r) != "passed" || len(expectationFindings(r)) != 0 {
			t.Fatalf("freshness boundary %s should pass: %+v", ts, r.Findings)
		}
	}
	stale := run(`{"id":1,"ts":"2026-02-02T04:05:05Z"}` + "\n")
	if expectationStatus(stale) != "failed" {
		t.Fatalf("stale freshness should fail: %+v", stale.Findings)
	}
	sawAge := false
	for _, f := range expectationFindings(stale) {
		if f.Code == "expectation_freshness_failed" && strings.Contains(f.Message, "older than maxAge 24h0m0s") {
			if f.Evidence == nil || f.Evidence.Metric != "freshness" ||
				f.Evidence.BaselineValue != commitTime.Format(time.RFC3339Nano) ||
				f.Evidence.ObservedValue != "2026-02-02T04:05:05Z" {
				t.Fatalf("freshness age evidence = %+v", f.Evidence)
			}
			sawAge = true
		}
	}
	if !sawAge {
		t.Fatalf("missing stale freshness diagnostic: %+v", stale.Findings)
	}
	future := run(`{"id":1,"ts":"2026-02-03T05:05:07Z"}` + "\n")
	sawSkew := false
	for _, f := range expectationFindings(future) {
		if f.Code == "expectation_freshness_failed" && strings.Contains(f.Message, "newer than evaluation reference by more than maxFutureSkew") {
			sawSkew = true
		}
	}
	if !sawSkew {
		t.Fatalf("missing future skew diagnostic: %+v", future.Findings)
	}
	missing := run(`{"id":1,"ts":null}` + "\n")
	if expectationStatus(missing) != "failed" || missing.Outcome != "fail" {
		t.Fatalf("missing freshness values should fail: outcome=%s status=%s", missing.Outcome, expectationStatus(missing))
	}
	sawMissing := false
	for _, f := range expectationFindings(missing) {
		if f.Code == "expectation_freshness_failed" && strings.Contains(f.Message, "has no timestamp values") {
			sawMissing = true
		}
	}
	if !sawMissing {
		t.Fatalf("missing freshness diagnostic: %+v", missing.Findings)
	}
}

func TestStatsDistributionFieldCapAndOrdering(t *testing.T) {
	makeRecords := func(n int) []rawRecord {
		records := make([]rawRecord, n)
		for i := range records {
			v := fmt.Sprintf("v%05d", i)
			records[i] = rawRecord{
				Raw:     map[string]any{"f": v},
				Coerced: map[string]any{"f": v},
			}
		}
		return records
	}
	atCap := buildDistributionFieldStats(makeRecords(maxDistinctTrack), "f")
	if atCap.distinct != int64(maxDistinctTrack) || atCap.distinctTrunc || atCap.categoriesTrunc {
		t.Fatalf("at cap stats = %+v", atCap)
	}
	overCap := buildDistributionFieldStats(makeRecords(maxDistinctTrack+1), "f")
	if overCap.distinct != int64(maxDistinctTrack) || !overCap.distinctTrunc || !overCap.categoriesTrunc {
		t.Fatalf("over cap stats = %+v", overCap)
	}
	if overCap.nonNull != int64(maxDistinctTrack+1) {
		t.Fatalf("over cap nonNull = %d", overCap.nonNull)
	}

	records := []rawRecord{
		{Raw: map[string]any{"f": 1}, Coerced: map[string]any{"f": 1}},
		{Raw: map[string]any{"f": nil}, Coerced: map[string]any{"f": nil}},
		{Raw: map[string]any{"f": "2"}, Coerced: map[string]any{"f": 2.0}},
		{Raw: map[string]any{}, Coerced: map[string]any{}},
		{Raw: map[string]any{"f": 3}, Coerced: map[string]any{"f": 3}},
	}
	st := buildDistributionFieldStats(records, "f")
	if st.rows != 5 || st.nulls != 1 || st.nonNull != 3 || st.distinct != 3 || st.numericCount != 3 {
		t.Fatalf("stats = %+v", st)
	}
	if st.nullRatio() != 0.2 || st.distinctRatio() != 0.6 {
		t.Fatalf("ratios = %v %v", st.nullRatio(), st.distinctRatio())
	}
	if mean, ok := st.mean(); !ok || mean != 2 {
		t.Fatalf("mean = %v %t", mean, ok)
	}
	dist := st.distribution()
	if len(dist) != 3 || dist["n:1"] != 1.0/3.0 || dist["n:2"] != 1.0/3.0 || dist["n:3"] != 1.0/3.0 {
		t.Fatalf("distribution = %+v", dist)
	}
}

func TestStatsExpectationFieldSelectionDeterministic(t *testing.T) {
	fields := make([]client.ContractField, 0, 70)
	for i := range 70 {
		fields = append(fields, client.ContractField{Name: fmt.Sprintf("field_%02d", i), Type: client.ContractFieldType{Type: "string"}})
	}
	doc := &client.DatasetContract{Schema: &client.ContractSchema{Fields: fields}}
	policy := &client.ContractDistributionExpectation{
		NumericFields:     []string{"zeta"},
		CategoricalFields: []string{"alpha"},
	}
	cur := []rawRecord{{Raw: map[string]any{"observed": "x"}, Coerced: map[string]any{}}}
	base := []rawRecord{{Raw: map[string]any{"legacy": "y"}, Coerced: map[string]any{}}}
	first := distributionExpectationFields(doc, policy, cur, base)
	if len(first) != 64 {
		t.Fatalf("fields len = %d: %v", len(first), first)
	}
	if first[0] != "alpha" || first[1] != "field_00" || first[62] != "field_61" || first[63] != "zeta" {
		t.Fatalf("fields order = %v", first)
	}
	for i := range 16 {
		again := distributionExpectationFields(doc, policy, cur, base)
		if strings.Join(again, ",") != strings.Join(first, ",") {
			t.Fatalf("run %d fields drifted: %v vs %v", i, again, first)
		}
	}

	if got := sortedCategoryLabels([]string{"s:b", "n:2", "v:", "s:a", "t:x"}, 3); got != ",2,a,..." {
		t.Fatalf("sortedCategoryLabels = %q", got)
	}
	for key, want := range map[string]string{"s:a": "a", "n:2": "2", "t:x": "x", "j:{}": "{}", "v:": "", "plain": "plain"} {
		if got := categoryDisplay(key); got != want {
			t.Fatalf("categoryDisplay(%q) = %q, want %q", key, got, want)
		}
	}
	if n, ok := embeddingVectorLength("[1,2,3]"); !ok || n != 3 {
		t.Fatalf("embeddingVectorLength([1,2,3]) = %d %t", n, ok)
	}
	if n, ok := embeddingVectorLength("1, 2"); !ok || n != 2 {
		t.Fatalf("embeddingVectorLength(1, 2) = %d %t", n, ok)
	}
	if _, ok := embeddingVectorLength("1,x"); ok {
		t.Fatal("embeddingVectorLength(1,x) accepted invalid vector")
	}
}

func TestStatsPSIAndModelMetricsNumericParity(t *testing.T) {
	if got := computePSI(nil, nil, true); got != 0 {
		t.Fatalf("empty PSI = %v", got)
	}
	if got := computePSI(map[string]float64{"s:a": 0.5, "s:b": 0.5}, map[string]float64{"s:a": 0.5, "s:b": 0.5}, true); got != 0 {
		t.Fatalf("identical categorical PSI = %v", got)
	}
	if got := computePSI(map[string]float64{"n:1": 0.5}, map[string]float64{"n:2": 0.5}, false); got != 4 {
		t.Fatalf("missing-key PSI = %v, want 4", got)
	}
	categoricalBase := map[string]float64{"s:a": 0.5, "s:b": 0.5}
	categoricalCur := map[string]float64{"s:a": 1}
	for i := range 32 {
		got := computePSI(categoricalBase, categoricalCur, true)
		if math.Abs(got-6.907755778982) > 1e-9 {
			t.Fatalf("categorical PSI run %d = %.12f", i, got)
		}
	}

	if got := computeNumericPSI(nil, nil); got != 0 {
		t.Fatalf("empty numeric PSI = %v", got)
	}
	if got := computeNumericPSI([]float64{5, 5}, []float64{5}); got != 0 {
		t.Fatalf("constant numeric PSI = %v", got)
	}
	shifted := computeNumericPSI([]float64{0, 0, 0, 0}, []float64{10, 10, 10, 10})
	wantShifted := 2 * math.Log(1000001)
	if math.Abs(shifted-wantShifted) > 1e-9 {
		t.Fatalf("shifted numeric PSI = %.12f, want %.12f", shifted, wantShifted)
	}
	for i := range 32 {
		if got := computeNumericPSI([]float64{0, 0, 0, 0}, []float64{10, 10, 10, 10}); got != shifted {
			t.Fatalf("numeric PSI run %d = %.12f, want %.12f", i, got, shifted)
		}
	}

	records := []rawRecord{
		{Raw: map[string]any{"label": "cat", "pred": "cat"}, Coerced: map[string]any{"label": "cat", "pred": "cat"}},
		{Raw: map[string]any{"label": "dog", "pred": "dog"}, Coerced: map[string]any{"label": "dog", "pred": "dog"}},
		{Raw: map[string]any{"label": "cat", "pred": "dog"}, Coerced: map[string]any{"label": "cat", "pred": "dog"}},
		{Raw: map[string]any{"label": "bird", "pred": "bird"}, Coerced: map[string]any{"label": "bird", "pred": "bird"}},
		{Raw: map[string]any{"label": "", "pred": ""}, Coerced: map[string]any{"label": "", "pred": ""}},
		{Raw: map[string]any{"label": "cat", "pred": nil}, Coerced: map[string]any{"label": "cat", "pred": nil}},
	}
	m, ok := computeModelEvaluationMetrics(records, "label", "pred")
	if !ok || m.samples != 4 {
		t.Fatalf("model metrics ok=%t %+v", ok, m)
	}
	if math.Abs(m.accuracy-0.75) > 1e-12 ||
		math.Abs(m.precision-2.5/3.0) > 1e-12 ||
		math.Abs(m.recall-2.5/3.0) > 1e-12 ||
		math.Abs(m.f1-(2.0/3.0+2.0/3.0+1.0)/3.0) > 1e-12 {
		t.Fatalf("model metrics = %+v", m)
	}
	for i := range 16 {
		again, ok := computeModelEvaluationMetrics(records, "label", "pred")
		if !ok || again != m {
			t.Fatalf("model metrics run %d drifted: %+v vs %+v", i, again, m)
		}
	}
}
