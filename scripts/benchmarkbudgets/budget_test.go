package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func resultFor(t *testing.T, report Report, scenario, metric string, op string) Result {
	t.Helper()
	for _, res := range report.Results {
		if res.Scenario == scenario && res.Metric == metric && res.Op == op {
			return res
		}
	}
	t.Fatalf("no result for %s metric=%s op=%s; got %+v", scenario, metric, op, report.Results)
	return Result{}
}

func TestLoadConfigRejectsUnknownField(t *testing.T) {
	dir := t.TempDir()
	path := writeTemp(t, dir, "bad.yaml", `schemaVersion: 1
profile: smoke
typoField: true
rules:
  - benchmark: BenchmarkA
    checks:
      - {metric: x, op: eq, value: 1, severity: hard}
`)
	_, err := LoadConfig(path)
	if err == nil || !strings.Contains(err.Error(), "typoField") {
		t.Fatalf("LoadConfig error = %v, want unknown field typoField", err)
	}
}

func TestValidateConfigRejectsInvalidDefinitions(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "bad op",
			yaml: baseConfig(`{metric: x, op: ~, value: 1, severity: hard}`),
			want: "op=",
		},
		{
			name: "baseline without tolerance",
			yaml: baseConfig(`{metric: x, op: lte, baseline: 1, severity: hard}`),
			want: "tolerance_pct",
		},
		{
			name: "floor tolerance leaves nonpositive limit",
			yaml: baseConfig(`{metric: x, op: gte, baseline: 1, tolerance_pct: 100, severity: hard}`),
			want: "non-positive floor",
		},
		{
			name: "relational median rejected",
			yaml: baseConfig(`{metric: x, op: eq_metric, other_metric: y, aggregation: median, severity: hard}`),
			want: "aggregation=all",
		},
		{
			name: "eq median rejected",
			yaml: baseConfig(`{metric: x, op: eq, value: 1, aggregation: median, severity: hard}`),
			want: "aggregation=all",
		},
		{
			name: "bad severity",
			yaml: baseConfig(`{metric: x, op: lt, value: 1, severity: warn}`),
			want: "severity=",
		},
		{
			name: "duplicate benchmark",
			yaml: `schemaVersion: 1
profile: smoke
rules:
  - benchmark: BenchmarkA
    checks: [{metric: x, op: lt, value: 1, severity: hard}]
  - benchmark: BenchmarkA
    checks: [{metric: y, op: lt, value: 1, severity: hard}]
`,
			want: "duplicate rule",
		},
		{
			name: "duplicate check id",
			yaml: `schemaVersion: 1
profile: smoke
rules:
  - benchmark: BenchmarkA
    checks:
      - {id: same, metric: x, op: lt, value: 1, severity: hard}
      - {id: same, metric: y, op: lt, value: 1, severity: hard}
`,
			want: "duplicate check id",
		},
		{
			name: "comparison references missing benchmark",
			yaml: `schemaVersion: 1
profile: smoke
rules:
  - benchmark: BenchmarkA
    checks: [{metric: x, op: lt, value: 1, severity: hard}]
comparisons:
  - id: ratio
    severity: soft
    left: {benchmark: BenchmarkA, metric: x}
    right: {benchmark: BenchmarkMissing, metric: x}
    op: lte_ratio
    value: 2
`,
			want: "has no rule",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeTemp(t, dir, "config.yaml", tc.yaml)
			_, err := LoadConfig(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func baseConfig(check string) string {
	return `schemaVersion: 1
profile: smoke
rules:
  - benchmark: BenchmarkA
    checks: [` + check + `]
`
}

func TestLoadRecordsParsesJSONLAndReportsErrors(t *testing.T) {
	records, err := LoadRecords([]string{filepath.Join("testdata", "metrics-pass.jsonl")})
	if err != nil {
		t.Fatalf("LoadRecords: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("len(records) = %d, want 3", len(records))
	}
	if records[0].Benchmark != "BenchmarkAlpha" || records[0].Mode != "smoke" {
		t.Fatalf("first record = %+v", records[0])
	}
	if got := records[1].Metrics["op_ms"]; got != 18 {
		t.Fatalf("op_ms = %v, want 18", got)
	}

	_, err = LoadRecords([]string{filepath.Join("testdata", "metrics-malformed.jsonl")})
	if err == nil {
		t.Fatal("LoadRecords(malformed) succeeded, want error")
	}
	if !strings.Contains(err.Error(), "metrics-malformed.jsonl:2: decode metrics JSON") {
		t.Fatalf("error = %v, want file:line context", err)
	}

	dir := t.TempDir()
	wrongSchema := writeTemp(t, dir, "schema.jsonl",
		`{"schemaVersion":2,"benchmark":"BenchmarkA","mode":"smoke","metrics":{"x":1}}`+"\n")
	if _, err := LoadRecords([]string{wrongSchema}); err == nil || !strings.Contains(err.Error(), "schemaVersion=2") {
		t.Fatalf("wrong schema error = %v, want schemaVersion=2", err)
	}
	missingMetrics := writeTemp(t, dir, "nometrics.jsonl",
		`{"schemaVersion":1,"benchmark":"BenchmarkA","mode":"smoke"}`+"\n")
	if _, err := LoadRecords([]string{missingMetrics}); err == nil || !strings.Contains(err.Error(), "metrics object is required") {
		t.Fatalf("missing metrics error = %v", err)
	}
}

func TestEvaluatePassesUsingMedianAndInvariants(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join("testdata", "config-eval.yaml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	records, err := LoadRecords([]string{filepath.Join("testdata", "metrics-pass.jsonl")})
	if err != nil {
		t.Fatalf("LoadRecords: %v", err)
	}
	report := Evaluate(cfg, records, false)
	if report.Failed() {
		t.Fatalf("report failed unexpectedly: %+v", report.Results)
	}
	if report.HardFailures != 0 || report.Warnings != 0 {
		t.Fatalf("hard=%d warnings=%d, want 0/0", report.HardFailures, report.Warnings)
	}
	op := resultFor(t, report, "BenchmarkAlpha", "op_ms", "lte")
	if op.Status != StatusPass || op.Observed != "18" || op.Limit != "20 (baseline=10 tolerance=+100%)" {
		t.Fatalf("op_ms result = %+v", op)
	}
	if op.Aggregation != "median" || op.Samples != 3 {
		t.Fatalf("op_ms aggregation/samples = %q/%d", op.Aggregation, op.Samples)
	}
	// cpu_ms median is 5 (outlier 100 ignored for the soft median budget).
	cpu := resultFor(t, report, "BenchmarkAlpha", "cpu_ms", "lte")
	if cpu.Status != StatusPass || cpu.Observed != "5" || cpu.Limit != "6 (baseline=5 tolerance=+20%)" {
		t.Fatalf("cpu_ms result = %+v", cpu)
	}
	// Optional metric is skipped; optional missing benchmark is skipped.
	var skipped int
	for _, res := range report.Results {
		if res.Status == StatusSkip {
			skipped++
		}
	}
	if skipped != 2 {
		t.Fatalf("skipped = %d, want 2 (optional metric + optional benchmark)", skipped)
	}
}

func TestEvaluateDetectsInvariantHardFailAndSoftWarning(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join("testdata", "config-eval.yaml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	records, err := LoadRecords([]string{filepath.Join("testdata", "metrics-violations.jsonl")})
	if err != nil {
		t.Fatalf("LoadRecords: %v", err)
	}
	report := Evaluate(cfg, records, false)
	if !report.Failed() {
		t.Fatal("report passed, want hard failure")
	}
	rel := resultFor(t, report, "BenchmarkAlpha", "correct", "eq_metric")
	if rel.Status != StatusFail || !strings.Contains(rel.Detail, "1/3 records violate") {
		t.Fatalf("relation result = %+v", rel)
	}
	op := resultFor(t, report, "BenchmarkAlpha", "op_ms", "lte")
	if op.Status != StatusFail || op.Observed != "30" || op.Limit != "20 (baseline=10 tolerance=+100%)" {
		t.Fatalf("op_ms result = %+v", op)
	}
	cpu := resultFor(t, report, "BenchmarkAlpha", "cpu_ms", "lte")
	if cpu.Status != StatusWarn || cpu.Observed != "8" || cpu.Limit != "6 (baseline=5 tolerance=+20%)" {
		t.Fatalf("cpu_ms result = %+v", cpu)
	}
}

func TestEvaluateSoftOnlyWarnsUnlessFailSoft(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join("testdata", "config-eval.yaml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	records, err := LoadRecords([]string{filepath.Join("testdata", "metrics-soft-only.jsonl")})
	if err != nil {
		t.Fatalf("LoadRecords: %v", err)
	}
	pass := Evaluate(cfg, records, false)
	if pass.Failed() || pass.Warnings == 0 || pass.HardFailures != 0 {
		t.Fatalf("fail-soft=false report = %+v", pass)
	}
	fail := Evaluate(cfg, records, true)
	if !fail.Failed() || fail.HardFailures != 0 || fail.Warnings == 0 {
		t.Fatalf("fail-soft=true report = %+v", fail)
	}
}

func TestEvaluateMissingMetricsAndModeFiltering(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join("testdata", "config-eval.yaml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	dir := t.TempDir()
	otherMode := writeTemp(t, dir, "full.jsonl",
		`{"schemaVersion":1,"benchmark":"BenchmarkAlpha","mode":"full","metrics":{"items":2,"correct":2,"total":2,"op_ms":12,"cpu_ms":4}}`+"\n")
	recs, err := LoadRecords([]string{otherMode})
	if err != nil {
		t.Fatalf("LoadRecords: %v", err)
	}
	report := Evaluate(cfg, recs, false)
	if report.Ignored != 1 {
		t.Fatalf("ignored = %d, want 1", report.Ignored)
	}
	if report.HardFailures == 0 {
		t.Fatal("missing required benchmark in matching mode should fail")
	}
	foundCoverage := false
	for _, res := range report.Results {
		if res.Kind == "coverage" && res.Scenario == "BenchmarkAlpha" && res.Status == StatusFail {
			foundCoverage = true
		}
	}
	if !foundCoverage {
		t.Fatalf("no coverage failure in %+v", report.Results)
	}

	// Missing a required metric (cpu_ms is required in the fixture) fails;
	// missing optional metrics skip.
	missingMetric := writeTemp(t, dir, "missing-metric.jsonl",
		`{"schemaVersion":1,"benchmark":"BenchmarkAlpha","mode":"smoke","metrics":{"items":2,"correct":2,"total":2,"op_ms":12}}`+"\n")
	recs, err = LoadRecords([]string{missingMetric})
	if err != nil {
		t.Fatalf("LoadRecords: %v", err)
	}
	report = Evaluate(cfg, recs, false)
	cpu := resultFor(t, report, "BenchmarkAlpha", "cpu_ms", "lte")
	if cpu.Status != StatusWarn || !strings.Contains(cpu.Observed, "missing") {
		t.Fatalf("cpu missing result = %+v", cpu)
	}
	opt := resultFor(t, report, "BenchmarkAlpha", "optional_metric", "lte")
	if opt.Status != StatusSkip {
		t.Fatalf("optional metric result = %+v", opt)
	}
}

func TestEvaluateComparisons(t *testing.T) {
	dir := t.TempDir()
	configPath := writeTemp(t, dir, "comparison.yaml", `schemaVersion: 1
profile: smoke
rules:
  - benchmark: BenchmarkLeft
    checks: [{metric: v, op: gte, value: 0, severity: hard}]
  - benchmark: BenchmarkRight
    checks: [{metric: v, op: gte, value: 0, severity: hard}]
comparisons:
  - id: growth
    severity: hard
    left: {benchmark: BenchmarkLeft, metric: x}
    right: {benchmark: BenchmarkRight, metric: x}
    op: lte_ratio
    value: 2
`)
	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	metricsPass := writeTemp(t, dir, "ratio-pass.jsonl", strings.Join([]string{
		`{"schemaVersion":1,"benchmark":"BenchmarkLeft","mode":"smoke","metrics":{"v":1,"x":30}}`,
		`{"schemaVersion":1,"benchmark":"BenchmarkLeft","mode":"smoke","metrics":{"v":1,"x":40}}`,
		`{"schemaVersion":1,"benchmark":"BenchmarkLeft","mode":"smoke","metrics":{"v":1,"x":100}}`,
		`{"schemaVersion":1,"benchmark":"BenchmarkRight","mode":"smoke","metrics":{"v":1,"x":50}}`,
	}, "\n")+"\n")
	recs, err := LoadRecords([]string{metricsPass})
	if err != nil {
		t.Fatalf("LoadRecords: %v", err)
	}
	report := Evaluate(cfg, recs, false)
	if report.Failed() {
		t.Fatalf("ratio pass failed: %+v", report.Results)
	}
	var growth *Result
	for i := range report.Results {
		if report.Results[i].Kind == "growth" {
			growth = &report.Results[i]
		}
	}
	if growth == nil || growth.Status != StatusPass || !strings.Contains(growth.Observed, "0.8") {
		t.Fatalf("growth result = %+v", growth)
	}

	metricsFail := writeTemp(t, dir, "ratio-fail.jsonl", strings.Join([]string{
		`{"schemaVersion":1,"benchmark":"BenchmarkLeft","mode":"smoke","metrics":{"v":1,"x":300}}`,
		`{"schemaVersion":1,"benchmark":"BenchmarkRight","mode":"smoke","metrics":{"v":1,"x":50}}`,
	}, "\n")+"\n")
	recs, err = LoadRecords([]string{metricsFail})
	if err != nil {
		t.Fatalf("LoadRecords: %v", err)
	}
	report = Evaluate(cfg, recs, false)
	if !report.Failed() {
		t.Fatal("ratio fail did not fail")
	}
}

func TestRunCLIValidateEvaluateAndExitCodes(t *testing.T) {
	cfg := filepath.Join("testdata", "config-eval.yaml")
	pass := filepath.Join("testdata", "metrics-pass.jsonl")
	violations := filepath.Join("testdata", "metrics-violations.jsonl")
	softOnly := filepath.Join("testdata", "metrics-soft-only.jsonl")

	t.Run("validate", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"--validate-config", "--config", cfg}, &out, &errOut)
		if code != 0 {
			t.Fatalf("code=%d stderr=%s", code, errOut.String())
		}
		if !strings.Contains(out.String(), "OK "+cfg+": profile=smoke") {
			t.Fatalf("stdout = %q", out.String())
		}
	})

	t.Run("pass output includes scenario metric observed limit", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"--config", cfg, "--metrics", pass}, &out, &errOut)
		if code != 0 {
			t.Fatalf("code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
		}
		text := out.String()
		for _, want := range []string{"[PASS]", "BenchmarkAlpha.op_ms", "observed=18", "limit=20 (baseline=10 tolerance=+100%)", "benchmark-budgets: PASS"} {
			if !strings.Contains(text, want) {
				t.Fatalf("stdout missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("hard violation exits 1", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"--config", cfg, "--metrics", violations}, &out, &errOut)
		if code != 1 {
			t.Fatalf("code=%d want 1; stderr=%s", code, errOut.String())
		}
		text := out.String()
		for _, want := range []string{"[FAIL]", "[WARN]", "BenchmarkAlpha.correct", "BenchmarkAlpha.op_ms", "observed=30", "limit=20", "benchmark-budgets: FAIL"} {
			if !strings.Contains(text, want) {
				t.Fatalf("stdout missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("soft only passes without fail-soft and fails with it", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if code := run([]string{"--config", cfg, "--metrics", softOnly}, &out, &errOut); code != 0 {
			t.Fatalf("default code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
		}
		if !strings.Contains(out.String(), "warnings=1") && !strings.Contains(out.String(), "warnings=2") {
			t.Fatalf("expected warnings in summary:\n%s", out.String())
		}
		out.Reset()
		errOut.Reset()
		if code := run([]string{"--config", cfg, "--metrics", softOnly, "--fail-soft"}, &out, &errOut); code != 1 {
			t.Fatalf("fail-soft code=%d want 1 stdout=%s", code, out.String())
		}
	})

	t.Run("malformed metrics exits 2", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"--config", cfg, "--metrics", filepath.Join("testdata", "metrics-malformed.jsonl")}, &out, &errOut)
		if code != 2 {
			t.Fatalf("code=%d want 2 stdout=%s", code, out.String())
		}
		if !strings.Contains(errOut.String(), "metrics-malformed.jsonl:2") {
			t.Fatalf("stderr = %q", errOut.String())
		}
	})

	t.Run("usage error exits 2", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run(nil, &out, &errOut)
		if code != 2 {
			t.Fatalf("code=%d want 2", code)
		}
		if !strings.Contains(errOut.String(), "--config is required") {
			t.Fatalf("stderr = %q", errOut.String())
		}
	})
}

func TestRealBudgetConfigsValidateAndCoverQualificationScenarios(t *testing.T) {
	smoke, err := LoadConfig(filepath.Join("..", "benchmark-budgets", "smoke.yaml"))
	if err != nil {
		t.Fatalf("load smoke config: %v", err)
	}
	full, err := LoadConfig(filepath.Join("..", "benchmark-budgets", "full.yaml"))
	if err != nil {
		t.Fatalf("load full config: %v", err)
	}
	qualification, err := LoadConfig(filepath.Join("..", "benchmark-budgets", "qualification.yaml"))
	if err != nil {
		t.Fatalf("load qualification config: %v", err)
	}
	if smoke.Profile != "smoke" || full.Profile != "full" || qualification.Profile != "smoke" {
		t.Fatalf("profiles = %q/%q/%q", smoke.Profile, full.Profile, qualification.Profile)
	}

	smokeRequired := requiredBenchmarks(smoke)
	for _, name := range []string{
		"BenchmarkColdDaemonStartup",
		"BenchmarkPublicationRecovery",
		"BenchmarkRepositoryStartup",
		"BenchmarkBackfillPlanning",
		"BenchmarkBackfillScaling/items=10000/load_manifest",
		"BenchmarkBackfillScaling/items=10000/item_lookup",
		"BenchmarkBackfillScaling/items=10000/update_item_write",
		"BenchmarkHistoricalJobLookup/inspect_by_id",
		"BenchmarkWorkerInputTransfer",
		"BenchmarkDirectoryIngestion",
		"BenchmarkDashboardQueries",
		"BenchmarkBackupUnderLoad",
		"BenchmarkConcurrentPublication",
		"BenchmarkConcurrentPublicationScale/publishers=32",
		"BenchmarkRetentionSweep",
		"BenchmarkIndexQuery/jobs",
		"BenchmarkIndexQuery/revisions",
		"BenchmarkIndexQuery/dag",
		"BenchmarkIndexQuery/consumers",
		"BenchmarkIndexQuery/compare",
		"BenchmarkOperationsMatrix/provenance_indexes",
		"BenchmarkOperationsMatrix/deep_check",
		"BenchmarkOperationsMatrix/connectors",
		"BenchmarkOperationsMatrix/events",
		"BenchmarkOperationsMatrix/dataset_explorer",
		"BenchmarkOperationsMatrix/usage_queries",
	} {
		if !smokeRequired[name] {
			t.Errorf("smoke config missing required benchmark %s", name)
		}
	}

	fullRequired := requiredBenchmarks(full)
	for _, name := range []string{
		"BenchmarkHistoricalJobLookup/inspect_by_id",
		"BenchmarkHistoricalJobLookup/inspect_by_output_commit",
		"BenchmarkHistoricalJobLookup/list_history_page",
		"BenchmarkHistoricalJobLookup/query_by_output_commit",
		"BenchmarkHistoricalJobLookup/query_success_page",
		"BenchmarkPublicationRecovery",
		"BenchmarkBackfillPlanning",
		"BenchmarkBackfillScaling/items=100000/load_manifest",
		"BenchmarkBackfillScaling/items=100000/item_lookup",
		"BenchmarkBackfillScaling/items=100000/state_scan",
		"BenchmarkBackfillScaling/items=100000/reconcile_pass",
		"BenchmarkBackfillScaling/items=100000/update_item_write",
		"BenchmarkBackfillScaling/items=100000/lifecycle_updates_sample",
		"BenchmarkRepositoryStartup",
		"BenchmarkConcurrentPublicationScale/publishers=32",
		"BenchmarkConcurrentPublicationScale/publishers=64",
		"BenchmarkConcurrentPublicationScale/publishers=128",
		"BenchmarkWorkerInputTransfer",
		"BenchmarkDirectoryIngestion",
		"BenchmarkDashboardQueries",
		"BenchmarkBackupUnderLoad",
		"BenchmarkColdDaemonStartup",
		"BenchmarkBackupWithCAS",
		"BenchmarkIndexQuery/jobs",
		"BenchmarkIndexQuery/revisions",
		"BenchmarkIndexQuery/dag",
		"BenchmarkIndexQuery/consumers",
		"BenchmarkIndexQuery/compare",
		"BenchmarkOperationsMatrix/provenance_indexes",
		"BenchmarkOperationsMatrix/deep_check",
		"BenchmarkOperationsMatrix/connectors",
		"BenchmarkOperationsMatrix/events",
		"BenchmarkOperationsMatrix/dataset_explorer",
		"BenchmarkOperationsMatrix/usage_queries",
	} {
		if !fullRequired[name] {
			t.Errorf("full config missing required benchmark %s", name)
		}
	}

	qualificationRequired := requiredBenchmarks(qualification)
	for _, name := range []string{
		"BenchmarkPublicationRecoveryIndexed",
		"BenchmarkRepositoryStartupIndexed",
		"BenchmarkLargeObjectTransfer",
		"BenchmarkSmallFileTransfer",
		"BenchmarkIndexQuery/jobs",
		"BenchmarkIndexQuery/revisions",
		"BenchmarkIndexQuery/dag",
		"BenchmarkIndexQuery/consumers",
		"BenchmarkIndexQuery/compare",
		"BenchmarkOperationsMatrix/provenance_indexes",
		"BenchmarkOperationsMatrix/deep_check",
		"BenchmarkOperationsMatrix/connectors",
		"BenchmarkOperationsMatrix/events",
		"BenchmarkOperationsMatrix/dataset_explorer",
		"BenchmarkOperationsMatrix/usage_queries",
	} {
		if !qualificationRequired[name] {
			t.Errorf("qualification config missing required benchmark %s", name)
		}
	}

	// Unbaselined/known-slow retention and trigger full rules must be optional.
	for _, name := range []string{
		"BenchmarkRetentionSweep",
		"BenchmarkTriggerRecovery/unresolved_10000",
	} {
		if fullRequired[name] {
			t.Errorf("full config marks %s required, want optional until baselined", name)
		}
	}

	for _, cfg := range []*Config{smoke, full, qualification} {
		var hardInvariants, softBudgets, hardBudgets int
		for _, rule := range cfg.Rules {
			for _, chk := range rule.Checks {
				if chk.Severity == "hard" && chk.Kind == "invariant" {
					hardInvariants++
				}
				if chk.Severity == "hard" && chk.Kind == "budget" {
					hardBudgets++
				}
				if chk.Severity == "soft" {
					softBudgets++
				}
			}
		}
		if hardInvariants == 0 || hardBudgets == 0 || softBudgets == 0 {
			t.Errorf("%s: hard inv=%d hard budgets=%d soft budgets=%d; want all > 0", cfg.Profile, hardInvariants, hardBudgets, softBudgets)
		}
	}
	if len(full.Comparisons) == 0 {
		t.Error("full config has no growth comparisons")
	}
}

func requiredBenchmarks(cfg *Config) map[string]bool {
	out := map[string]bool{}
	for _, rule := range cfg.Rules {
		if rule.Required == nil || *rule.Required {
			out[rule.Benchmark] = true
		}
	}
	return out
}
