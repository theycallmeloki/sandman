package contracts

// Deterministic dataset-contract evaluator microbenchmarks.
//
// Each sub-benchmark builds a fixed synthetic request once (file contents via
// closures, fixed evaluation time/revision) and measures the full Evaluate
// path: file selection/sorting, parsing, schema validation, profiling,
// expectations/compatibility, drift/PSI when configured, report sorting, and
// key assembly. The repository records no gated contract-evaluator benchmark
// budget (see docs/contributing/benchmarks.md), so these benchmarks assert no
// wall-clock or allocation thresholds and are not wired into CI selectors;
// they only run when explicitly requested, e.g.:
//
//	go test ./internal/contracts -run '^$' \
//	  -bench '^BenchmarkEvaluateContractReport$' -benchtime=1x

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

var evalBenchmarkReportSink client.ContractReport

const evalBenchmarkCSVContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "bench-orders",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "region", "type": "string", "required": false, "nullable": true}
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "recordCount": {"min": 1, "max": 10000},
    "maxNullRatio": 0.25,
    "fieldExpectations": {"id": {"unique": true}}
  }
}`

const evalBenchmarkCompatBaseJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "bench-orders",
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
  "expectations": {"recordCount": {"min": 1, "max": 10000}}
}`

const evalBenchmarkCompatCurrentJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "bench-orders",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "region", "type": "string", "required": false, "nullable": true}
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {"recordCount": {"min": 1, "max": 10000}}
}`

const evalBenchmarkNullJSONLContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "bench-null",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "category", "type": "string", "required": false, "nullable": true},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "note", "type": "string", "required": false, "nullable": true}
    ]
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "recordCount": {"min": 1, "max": 10000},
    "maxNullRatio": 0.1,
    "fieldExpectations": {"category": {"maxNullRatio": 0.1}}
  }
}`

func evalBenchmarkContract(b *testing.B, raw string) *client.DatasetContract {
	b.Helper()
	doc, rep := Parse("bench.json", []byte(raw))
	if !rep.Valid {
		b.Fatalf("benchmark contract rejected: %+v", rep.Diagnostics)
	}
	return doc
}

func evalBenchmarkInput(doc *client.DatasetContract, hash, glob string, files ...FileSource) Input {
	return Input{
		Contract:       doc,
		ContractRef:    client.ContractRef{Name: doc.Name, Version: 2, Hash: hash},
		Revision:       evalParityFixedRevision(),
		PathGlob:       glob,
		EvaluationTime: time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC),
		Files:          files,
	}
}

func evalBenchmarkCSVRows(n int) string {
	var b strings.Builder
	b.WriteString("id,name,score,region\n")
	for i := range n {
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteByte(',')
		b.WriteString("name-")
		b.WriteString(strconv.Itoa(i % 97))
		b.WriteByte(',')
		if i%10 != 0 {
			b.WriteString(strconv.FormatFloat(float64(i%97)/10, 'f', 1, 64))
		}
		b.WriteByte(',')
		if i%2 == 0 {
			b.WriteString("us")
		} else {
			b.WriteString("eu")
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func evalBenchmarkJSONLNullRows(n int) string {
	var b strings.Builder
	for i := range n {
		category := `"cat-` + strconv.Itoa(i%5) + `"`
		if i%5 == 0 {
			category = "null"
		}
		score := strconv.FormatFloat(float64(i%50)/2, 'f', 1, 64)
		if i%5 == 0 {
			score = "null"
		}
		note := `"ok"` + strconv.Itoa(i%3)
		if i%10 == 0 {
			note = "null"
		}
		fmt.Fprintf(&b, `{"id":%d,"category":%s,"score":%s,"note":%s}`+"\n", i+1, category, score, note)
	}
	return b.String()
}

func evalBenchmarkDriftInput(b *testing.B, n int) Input {
	b.Helper()
	doc := evalBenchmarkContract(b, driftParityContract)
	var baseRows, currentRows strings.Builder
	for i := range n {
		baseCategory := []string{"A", "B", "C"}[i%3]
		fmt.Fprintf(&baseRows, `{"id":%d,"category":%q,"amount":%d,"legacy":"x","note":"alpha"}`+"\n",
			i+1, baseCategory, 10+(i%7))
		currentCategory := []string{"A", "B", "C"}[i%3]
		if i%9 == 0 {
			currentCategory = "D"
		}
		amount := strconv.Itoa(80 + i%11)
		if i%5 == 0 {
			amount = "null"
		}
		fmt.Fprintf(&currentRows, `{"id":%d,"category":%q,"amount":%s,"region":"us","note":1}`+"\n",
			i+1, currentCategory, amount)
	}
	in := evalBenchmarkInput(doc, strings.Repeat("b", 64), "/*.jsonl",
		fileSource("current.jsonl", currentRows.String()))
	in.BaselineRevision = &BaselineRevision{
		Revision: client.DatasetRevisionRef{
			Repo: "parity", Ref: "c000000000000000", Kind: "commit",
			Commit: "c000000000000000", Branch: "master",
		},
		CommitTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Files:      []FileSource{fileSource("base.jsonl", baseRows.String())},
	}
	return in
}

func BenchmarkEvaluateContractReport(b *testing.B) {
	cases := []struct {
		name        string
		input       Input
		wantOutcome string
	}{
		{
			name: "csv-conformance",
			input: evalBenchmarkInput(
				evalBenchmarkContract(b, evalBenchmarkCSVContractJSON),
				strings.Repeat("a", 64), "/*.csv",
				fileSource("data.csv", evalBenchmarkCSVRows(200)),
			),
			wantOutcome: "pass",
		},
		{
			name: "csv-compatibility",
			input: func() Input {
				current := evalBenchmarkContract(b, evalBenchmarkCompatCurrentJSON)
				base := evalBenchmarkContract(b, evalBenchmarkCompatBaseJSON)
				in := evalBenchmarkInput(current, strings.Repeat("a", 64), "/*.csv",
					fileSource("data.csv", evalBenchmarkCSVRows(200)))
				in.BaselineContract = base
				in.BaselineContractRef = &client.ContractRef{
					Name: base.Name, Version: 1, Hash: strings.Repeat("c", 64),
				}
				in.BaselineContractExplicit = true
				return in
			}(),
			wantOutcome: "pass",
		},
		{
			name: "null-jsonl",
			input: evalBenchmarkInput(
				evalBenchmarkContract(b, evalBenchmarkNullJSONLContractJSON),
				strings.Repeat("d", 64), "/*.jsonl",
				fileSource("data.jsonl", evalBenchmarkJSONLNullRows(200)),
			),
			wantOutcome: "fail",
		},
		{
			name:        "statistical-drift",
			input:       evalBenchmarkDriftInput(b, 80),
			wantOutcome: "warn",
		},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			report := Evaluate(tc.input)
			if report.Outcome != tc.wantOutcome || len(report.EvaluationKey) != 64 {
				b.Fatalf("benchmark %s fixture: outcome=%q want=%q key=%q findings=%+v gaps=%+v",
					tc.name, report.Outcome, tc.wantOutcome, report.EvaluationKey, report.Findings, report.Gaps)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				evalBenchmarkReportSink = Evaluate(tc.input)
			}
			b.StopTimer()
			if evalBenchmarkReportSink.EvaluationKey != report.EvaluationKey {
				b.Fatalf("benchmark %s changed evaluationKey during run", tc.name)
			}
		})
	}
}
