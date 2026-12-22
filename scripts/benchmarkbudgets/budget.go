package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const configSchemaVersion = 1

// Config is the machine-readable budget policy for one qualification profile
// (smoke CI vs full release qualification).
type Config struct {
	SchemaVersion int          `yaml:"schemaVersion"`
	Profile       string       `yaml:"profile"`
	Title         string       `yaml:"title"`
	Description   string       `yaml:"description"`
	Runner        RunnerSpec   `yaml:"runner"`
	Policy        PolicySpec   `yaml:"policy"`
	Rules         []Rule       `yaml:"rules"`
	Comparisons   []Comparison `yaml:"comparisons"`
}

type RunnerSpec struct {
	OS            string   `yaml:"os"`
	Arch          string   `yaml:"arch"`
	GoToolchain   string   `yaml:"goToolchain"`
	Filesystem    string   `yaml:"filesystem"`
	MinFreeGiB    float64  `yaml:"minFreeGiB"`
	MinFreeInodes int64    `yaml:"minFreeInodes"`
	Notes         []string `yaml:"notes"`
	Caveats       []string `yaml:"caveats"`
}

type PolicySpec struct {
	DefaultAggregation    string   `yaml:"defaultAggregation"`
	RecommendedSamples    int      `yaml:"recommendedSamples"`
	SoftViolations        string   `yaml:"softViolations"`
	FailOnMissingRequired *bool    `yaml:"failOnMissingRequired"`
	Guidance              []string `yaml:"guidance"`
}

type Rule struct {
	Benchmark   string  `yaml:"benchmark"`
	Description string  `yaml:"description"`
	Required    *bool   `yaml:"required"`
	Checks      []Check `yaml:"checks"`
}

type Check struct {
	ID           string   `yaml:"id"`
	Kind         string   `yaml:"kind"`
	Severity     string   `yaml:"severity"`
	Metric       string   `yaml:"metric"`
	Op           string   `yaml:"op"`
	Value        *float64 `yaml:"value"`
	Baseline     *float64 `yaml:"baseline"`
	TolerancePct *float64 `yaml:"tolerance_pct"`
	OtherMetric  string   `yaml:"other_metric"`
	Aggregation  string   `yaml:"aggregation"`
	IfMissing    string   `yaml:"if_missing"`
	Description  string   `yaml:"description"`
}

type Comparison struct {
	ID          string    `yaml:"id"`
	Description string    `yaml:"description"`
	Severity    string    `yaml:"severity"`
	Left        MetricRef `yaml:"left"`
	Right       MetricRef `yaml:"right"`
	Op          string    `yaml:"op"`
	Value       *float64  `yaml:"value"`
	Aggregation string    `yaml:"aggregation"`
	Required    *bool     `yaml:"required"`
}

type MetricRef struct {
	Benchmark string `yaml:"benchmark"`
	Metric    string `yaml:"metric"`
}

// MetricsRecord mirrors the harness JSONL schema documented in
// docs/contributing/benchmarks.md ("Structured metrics output").
type MetricsRecord struct {
	SchemaVersion int                `json:"schemaVersion"`
	Benchmark     string             `json:"benchmark"`
	Mode          string             `json:"mode"`
	RecordedAt    string             `json:"recordedAt"`
	Metrics       map[string]float64 `json:"metrics"`

	source string
	line   int
}

var (
	validOps = map[string]bool{
		"lte": true, "lt": true, "gte": true, "gt": true, "eq": true, "neq": true,
		"eq_metric": true, "lte_metric": true, "gte_metric": true,
	}
	validSeverities    = map[string]bool{"hard": true, "soft": true}
	validKinds         = map[string]bool{"invariant": true, "budget": true}
	validAggregations  = map[string]bool{"all": true, "median": true, "max": true, "min": true, "mean": true}
	validMissingPolicy = map[string]bool{"fail": true, "skip": true}
	relationalOps      = map[string]bool{"eq_metric": true, "lte_metric": true, "gte_metric": true}
	equalityOps        = map[string]bool{"eq": true, "neq": true}
)

// LoadConfig reads and strictly validates a YAML (or JSON, since YAML is a
// superset) budget config.
func LoadConfig(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("%s: decode config: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("%s: multiple YAML documents are not supported", path)
		}
		return nil, fmt.Errorf("%s: decode config: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &cfg, nil
}

// Validate checks the config schema and cross-field constraints so typos and
// ambiguous budgets fail loudly instead of silently passing.
func (c *Config) Validate() error {
	if c.SchemaVersion != configSchemaVersion {
		return fmt.Errorf("schemaVersion=%d, want %d", c.SchemaVersion, configSchemaVersion)
	}
	if strings.TrimSpace(c.Profile) == "" {
		return fmt.Errorf("profile is required")
	}
	if len(c.Rules) == 0 {
		return fmt.Errorf("at least one rule is required")
	}
	if c.Policy.DefaultAggregation != "" && !validAggregations[c.Policy.DefaultAggregation] {
		return fmt.Errorf("policy.defaultAggregation=%q is invalid", c.Policy.DefaultAggregation)
	}
	if c.Policy.SoftViolations != "" && c.Policy.SoftViolations != "warn" && c.Policy.SoftViolations != "fail" {
		return fmt.Errorf("policy.softViolations=%q, want warn or fail", c.Policy.SoftViolations)
	}
	if c.Policy.RecommendedSamples < 0 {
		return fmt.Errorf("policy.recommendedSamples must be non-negative")
	}

	seenBenchmarks := map[string]bool{}
	for i := range c.Rules {
		r := &c.Rules[i]
		if strings.TrimSpace(r.Benchmark) == "" {
			return fmt.Errorf("rules[%d]: benchmark is required", i)
		}
		if seenBenchmarks[r.Benchmark] {
			return fmt.Errorf("rules[%d]: duplicate rule for %s", i, r.Benchmark)
		}
		seenBenchmarks[r.Benchmark] = true
		if len(r.Checks) == 0 {
			return fmt.Errorf("rule %s: at least one check is required", r.Benchmark)
		}
		seenIDs := map[string]bool{}
		for j := range r.Checks {
			chk := &r.Checks[j]
			if chk.ID != "" {
				if seenIDs[chk.ID] {
					return fmt.Errorf("rule %s: duplicate check id %q", r.Benchmark, chk.ID)
				}
				seenIDs[chk.ID] = true
			}
			if err := validateCheck(chk, c.Policy); err != nil {
				return fmt.Errorf("rule %s check[%d] (%s): %w", r.Benchmark, j, chk.ID, err)
			}
		}
	}

	seenCompare := map[string]bool{}
	for i := range c.Comparisons {
		cmp := &c.Comparisons[i]
		if cmp.ID != "" {
			if seenCompare[cmp.ID] {
				return fmt.Errorf("comparisons[%d]: duplicate id %q", i, cmp.ID)
			}
			seenCompare[cmp.ID] = true
		}
		if cmp.Left.Benchmark == "" || cmp.Left.Metric == "" || cmp.Right.Benchmark == "" || cmp.Right.Metric == "" {
			return fmt.Errorf("comparisons[%d] (%s): left and right benchmark/metric are required", i, cmp.ID)
		}
		if !seenBenchmarks[cmp.Left.Benchmark] {
			return fmt.Errorf("comparisons[%d] (%s): left benchmark %s has no rule", i, cmp.ID, cmp.Left.Benchmark)
		}
		if !seenBenchmarks[cmp.Right.Benchmark] {
			return fmt.Errorf("comparisons[%d] (%s): right benchmark %s has no rule", i, cmp.ID, cmp.Right.Benchmark)
		}
		if cmp.Op != "lte_ratio" && cmp.Op != "gte_ratio" {
			return fmt.Errorf("comparisons[%d] (%s): op=%q, want lte_ratio or gte_ratio", i, cmp.ID, cmp.Op)
		}
		if cmp.Value == nil || *cmp.Value <= 0 {
			return fmt.Errorf("comparisons[%d] (%s): value must be a positive ratio", i, cmp.ID)
		}
		if cmp.Severity == "" {
			return fmt.Errorf("comparisons[%d] (%s): severity is required", i, cmp.ID)
		}
		if !validSeverities[cmp.Severity] {
			return fmt.Errorf("comparisons[%d] (%s): invalid severity %q", i, cmp.ID, cmp.Severity)
		}
		if cmp.Aggregation == "" {
			cmp.Aggregation = "median"
		}
		if cmp.Aggregation != "median" {
			return fmt.Errorf("comparisons[%d] (%s): aggregation=%q, only median is supported", i, cmp.ID, cmp.Aggregation)
		}
	}
	return nil
}

func validateCheck(chk *Check, policy PolicySpec) error {
	if strings.TrimSpace(chk.Metric) == "" {
		return fmt.Errorf("metric is required")
	}
	if !validOps[chk.Op] {
		return fmt.Errorf("op=%q is invalid", chk.Op)
	}
	if !validSeverities[chk.Severity] {
		return fmt.Errorf("severity=%q, want hard or soft", chk.Severity)
	}
	if chk.Kind == "" {
		if relationalOps[chk.Op] || equalityOps[chk.Op] {
			chk.Kind = "invariant"
		} else {
			chk.Kind = "budget"
		}
	}
	if !validKinds[chk.Kind] {
		return fmt.Errorf("kind=%q, want invariant or budget", chk.Kind)
	}
	if chk.IfMissing == "" {
		chk.IfMissing = "fail"
	}
	if !validMissingPolicy[chk.IfMissing] {
		return fmt.Errorf("if_missing=%q, want fail or skip", chk.IfMissing)
	}

	if relationalOps[chk.Op] {
		if chk.OtherMetric == "" {
			return fmt.Errorf("op %s requires other_metric", chk.Op)
		}
		if chk.Value != nil || chk.Baseline != nil || chk.TolerancePct != nil {
			return fmt.Errorf("op %s cannot use value/baseline/tolerance_pct", chk.Op)
		}
		if chk.Aggregation == "" {
			chk.Aggregation = "all"
		}
		if chk.Aggregation != "all" {
			return fmt.Errorf("op %s requires aggregation=all (got %q)", chk.Op, chk.Aggregation)
		}
		return nil
	}
	if chk.OtherMetric != "" {
		return fmt.Errorf("other_metric is only valid with relational ops")
	}

	switch chk.Op {
	case "eq", "neq":
		if chk.Value == nil {
			return fmt.Errorf("op %s requires value", chk.Op)
		}
		if chk.Baseline != nil || chk.TolerancePct != nil {
			return fmt.Errorf("op %s cannot use baseline/tolerance_pct", chk.Op)
		}
		if chk.Aggregation == "" {
			chk.Aggregation = "all"
		}
		if chk.Aggregation != "all" {
			return fmt.Errorf("op %s requires aggregation=all (got %q)", chk.Op, chk.Aggregation)
		}
	default: // lte, lt, gte, gt
		if chk.Value == nil && chk.Baseline == nil {
			return fmt.Errorf("op %s requires exactly one of value or baseline", chk.Op)
		}
		if chk.Value != nil && chk.Baseline != nil {
			return fmt.Errorf("op %s cannot set both value and baseline", chk.Op)
		}
		if chk.Baseline != nil {
			if chk.TolerancePct == nil {
				return fmt.Errorf("baseline requires tolerance_pct")
			}
			if *chk.TolerancePct < 0 {
				return fmt.Errorf("tolerance_pct must be non-negative")
			}
			if (chk.Op == "gte" || chk.Op == "gt") && *chk.TolerancePct >= 100 {
				return fmt.Errorf("tolerance_pct=%g leaves a non-positive floor for %s from baseline %g", *chk.TolerancePct, chk.Op, *chk.Baseline)
			}
			if *chk.Baseline < 0 {
				return fmt.Errorf("baseline must be non-negative")
			}
		} else if chk.TolerancePct != nil {
			return fmt.Errorf("tolerance_pct is only valid with baseline")
		}
		if chk.Aggregation == "" {
			if policy.DefaultAggregation != "" {
				chk.Aggregation = policy.DefaultAggregation
			} else {
				chk.Aggregation = "median"
			}
		}
		if !validAggregations[chk.Aggregation] {
			return fmt.Errorf("aggregation=%q is invalid", chk.Aggregation)
		}
	}
	return nil
}

// LoadRecords parses one or more JSONL metrics files, failing on malformed
// lines with file:line context instead of skipping silently.
func LoadRecords(paths []string) ([]MetricsRecord, error) {
	var out []MetricsRecord
	for _, path := range paths {
		recs, err := loadRecordFile(path)
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no benchmark metric records found in %s", strings.Join(paths, ", "))
	}
	return out, nil
}

func loadRecordFile(path string) ([]MetricsRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var out []MetricsRecord
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec MetricsRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("%s:%d: decode metrics JSON: %w", path, lineNo, err)
		}
		if rec.SchemaVersion != configSchemaVersion {
			return nil, fmt.Errorf("%s:%d: schemaVersion=%d, want %d", path, lineNo, rec.SchemaVersion, configSchemaVersion)
		}
		if strings.TrimSpace(rec.Benchmark) == "" {
			return nil, fmt.Errorf("%s:%d: benchmark name is required", path, lineNo)
		}
		if rec.Metrics == nil {
			return nil, fmt.Errorf("%s:%d: metrics object is required", path, lineNo)
		}
		rec.source = path
		rec.line = lineNo
		out = append(out, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s: read metrics: %w", path, err)
	}
	return out, nil
}

// Evaluate applies one profile config to the captured records. Records whose
// mode does not match the config profile are ignored and reported.
func Evaluate(cfg *Config, records []MetricsRecord, failSoft bool) Report {
	if cfg.Policy.SoftViolations == "fail" {
		failSoft = true
	}
	failMissing := true
	if cfg.Policy.FailOnMissingRequired != nil {
		failMissing = *cfg.Policy.FailOnMissingRequired
	}
	report := Report{
		Profile:  cfg.Profile,
		Records:  len(records),
		FailSoft: failSoft,
	}
	byBenchmark := map[string][]MetricsRecord{}
	for _, rec := range records {
		if rec.Mode != "" && rec.Mode != cfg.Profile {
			report.Ignored++
			continue
		}
		byBenchmark[rec.Benchmark] = append(byBenchmark[rec.Benchmark], rec)
	}

	for _, rule := range cfg.Rules {
		required := rule.Required == nil || *rule.Required
		recs := byBenchmark[rule.Benchmark]
		if len(recs) == 0 {
			if required && failMissing {
				report.add(Result{
					Status:   StatusFail,
					Severity: "hard",
					Kind:     "coverage",
					Scenario: rule.Benchmark,
					Metric:   "(record)",
					Op:       "present",
					Observed: "0 records",
					Limit:    ">=1 record",
					Detail:   "required benchmark missing from metrics",
				})
			} else if required {
				report.add(Result{
					Status:   StatusWarn,
					Severity: "soft",
					Kind:     "coverage",
					Scenario: rule.Benchmark,
					Metric:   "(record)",
					Op:       "present",
					Observed: "0 records",
					Limit:    ">=1 record",
					Detail:   "required benchmark missing (policy.failOnMissingRequired=false)",
				})
			} else {
				report.add(Result{
					Status:   StatusSkip,
					Severity: "soft",
					Kind:     "coverage",
					Scenario: rule.Benchmark,
					Metric:   "(record)",
					Op:       "present",
					Observed: "absent",
					Limit:    "optional",
					Detail:   "optional benchmark not present in this run",
				})
			}
			continue
		}
		for _, chk := range rule.Checks {
			report.add(evaluateCheck(rule.Benchmark, chk, recs))
		}
	}

	for _, cmp := range cfg.Comparisons {
		report.add(evaluateComparison(cmp, byBenchmark))
	}
	report.finalize()
	return report
}

func evaluateCheck(benchmark string, chk Check, recs []MetricsRecord) Result {
	base := Result{
		Severity:    chk.Severity,
		Kind:        chk.Kind,
		Scenario:    benchmark,
		Metric:      chk.Metric,
		Op:          chk.Op,
		Aggregation: chk.Aggregation,
		Samples:     len(recs),
	}
	if chk.ID != "" {
		base.CheckID = chk.ID
	}

	if relationalOps[chk.Op] {
		return evaluateRelational(base, chk, recs)
	}

	values := make([]float64, 0, len(recs))
	missing := 0
	for _, rec := range recs {
		v, ok := rec.Metrics[chk.Metric]
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			missing++
			continue
		}
		values = append(values, v)
	}
	if missing > 0 {
		if chk.IfMissing == "skip" {
			if len(values) == 0 {
				base.Status = StatusSkip
				base.Observed = "missing"
				base.Limit = checkLimitText(chk)
				base.Detail = "metric absent (if_missing=skip)"
				return base
			}
		} else {
			base.Status = violationStatus(chk.Severity)
			base.Observed = fmt.Sprintf("missing (%d/%d records)", missing, len(recs))
			base.Limit = checkLimitText(chk)
			base.Detail = "metric missing in one or more matched records"
			return base
		}
	}

	limitVal, limitText, limitErr := resolveLimit(chk)
	if limitErr != nil {
		base.Status = StatusFail
		base.Observed = "config error"
		base.Limit = "invalid"
		base.Detail = limitErr.Error()
		return base
	}
	base.Limit = limitText

	if chk.Aggregation == "all" {
		failed := 0
		var firstFail float64
		haveFail := false
		for _, v := range values {
			if !compareNumeric(v, chk.Op, limitVal) {
				failed++
				if !haveFail {
					firstFail = v
					haveFail = true
				}
			}
		}
		if failed > 0 {
			base.Status = violationStatus(chk.Severity)
			base.Observed = formatNumber(firstFail)
			base.Detail = fmt.Sprintf("%d/%d records violate", failed, len(values))
			return base
		}
		base.Status = StatusPass
		base.Observed = formatNumber(observedForAllPass(chk.Op, values))
		base.Detail = fmt.Sprintf("all %d record(s) satisfy", len(values))
		return base
	}

	agg := aggregate(values, chk.Aggregation)
	base.Observed = formatNumber(agg)
	if compareNumeric(agg, chk.Op, limitVal) {
		base.Status = StatusPass
	} else {
		base.Status = violationStatus(chk.Severity)
		base.Detail = fmt.Sprintf("%s of %d sample(s) exceeds budget", chk.Aggregation, len(values))
	}
	return base
}

func evaluateRelational(base Result, chk Check, recs []MetricsRecord) Result {
	base.Aggregation = "all"
	base.Limit = chk.OtherMetric
	failed := 0
	var failLeft, failRight float64
	var passLeft, passRight float64
	haveFail, havePass := false, false
	for _, rec := range recs {
		left, okLeft := rec.Metrics[chk.Metric]
		right, okRight := rec.Metrics[chk.OtherMetric]
		if !okLeft || !okRight || math.IsNaN(left) || math.IsNaN(right) || math.IsInf(left, 0) || math.IsInf(right, 0) {
			if chk.IfMissing == "skip" {
				continue
			}
			base.Status = violationStatus(chk.Severity)
			base.Observed = "missing"
			base.Limit = fmt.Sprintf("%s(%s)", chk.Op, chk.OtherMetric)
			base.Detail = "metric missing in one or more matched records"
			return base
		}
		ok := compareRelational(left, chk.Op, right)
		if !ok {
			failed++
			if !haveFail {
				failLeft, failRight = left, right
				haveFail = true
			}
		} else if !havePass {
			passLeft, passRight = left, right
			havePass = true
		}
	}
	if failed > 0 {
		base.Status = violationStatus(chk.Severity)
		base.Observed = formatNumber(failLeft)
		base.Limit = fmt.Sprintf("%s=%s", chk.OtherMetric, formatNumber(failRight))
		base.Detail = fmt.Sprintf("%d/%d records violate %s", failed, len(recs), chk.Op)
		return base
	}
	if !havePass {
		base.Status = StatusSkip
		base.Observed = "missing"
		base.Limit = chk.OtherMetric
		base.Detail = "metrics absent in all matched records (if_missing=skip)"
		return base
	}
	base.Status = StatusPass
	base.Observed = formatNumber(passLeft)
	base.Limit = fmt.Sprintf("%s=%s", chk.OtherMetric, formatNumber(passRight))
	base.Detail = fmt.Sprintf("all %d record(s) satisfy %s", len(recs), chk.Op)
	return base
}

func evaluateComparison(cmp Comparison, byBenchmark map[string][]MetricsRecord) Result {
	required := cmp.Required == nil || *cmp.Required
	res := Result{
		Severity:    cmp.Severity,
		Kind:        "growth",
		Scenario:    cmp.Left.Benchmark,
		Metric:      fmt.Sprintf("%s / %s.%s", cmp.Left.Metric, cmp.Right.Benchmark, cmp.Right.Metric),
		Op:          cmp.Op,
		Aggregation: cmp.Aggregation,
		Samples:     len(byBenchmark[cmp.Left.Benchmark]),
	}
	if cmp.ID != "" {
		res.CheckID = cmp.ID
	}
	if cmp.Value != nil {
		res.Limit = formatNumber(*cmp.Value)
	} else {
		res.Limit = "ratio"
	}
	leftVals, leftMissing := metricValues(byBenchmark[cmp.Left.Benchmark], cmp.Left.Metric)
	rightVals, rightMissing := metricValues(byBenchmark[cmp.Right.Benchmark], cmp.Right.Metric)
	if len(leftVals) == 0 || len(rightVals) == 0 || leftMissing > 0 || rightMissing > 0 {
		if !required {
			res.Status = StatusSkip
			res.Observed = "missing"
			res.Detail = "comparison inputs absent or optional"
			return res
		}
		res.Status = violationStatus(cmp.Severity)
		res.Observed = fmt.Sprintf("left=%d right=%d", len(leftVals), len(rightVals))
		res.Detail = "comparison input benchmark or metric missing"
		return res
	}
	left := aggregate(leftVals, "median")
	right := aggregate(rightVals, "median")
	if right == 0 {
		res.Status = violationStatus(cmp.Severity)
		res.Observed = "right median is 0"
		res.Detail = "cannot compute ratio"
		return res
	}
	ratio := left / right
	res.Observed = formatNumber(ratio) + fmt.Sprintf(" (left=%s right=%s)", formatNumber(left), formatNumber(right))
	ok := false
	switch cmp.Op {
	case "lte_ratio":
		ok = ratio <= *cmp.Value
	case "gte_ratio":
		ok = ratio >= *cmp.Value
	}
	if ok {
		res.Status = StatusPass
		res.Detail = fmt.Sprintf("median ratio within %s", cmp.Op)
	} else {
		res.Status = violationStatus(cmp.Severity)
		res.Detail = fmt.Sprintf("median ratio violates %s", cmp.Op)
	}
	return res
}

func metricValues(recs []MetricsRecord, metric string) ([]float64, int) {
	vals := make([]float64, 0, len(recs))
	missing := 0
	for _, rec := range recs {
		v, ok := rec.Metrics[metric]
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			missing++
			continue
		}
		vals = append(vals, v)
	}
	return vals, missing
}

func resolveLimit(chk Check) (float64, string, error) {
	if chk.Value != nil {
		return *chk.Value, formatNumber(*chk.Value), nil
	}
	if chk.Baseline == nil || chk.TolerancePct == nil {
		return 0, "", fmt.Errorf("missing value/baseline")
	}
	base := *chk.Baseline
	tol := *chk.TolerancePct
	switch chk.Op {
	case "lte", "lt":
		limit := base * (1 + tol/100)
		return limit, fmt.Sprintf("%s (baseline=%s tolerance=+%s%%)", formatNumber(limit), formatNumber(base), formatNumber(tol)), nil
	case "gte", "gt":
		limit := base * (1 - tol/100)
		return limit, fmt.Sprintf("%s (baseline=%s tolerance=-%s%%)", formatNumber(limit), formatNumber(base), formatNumber(tol)), nil
	default:
		return 0, "", fmt.Errorf("op %s does not use a numeric limit", chk.Op)
	}
}

func checkLimitText(chk Check) string {
	if chk.Value != nil {
		return formatNumber(*chk.Value)
	}
	if chk.Baseline != nil && chk.TolerancePct != nil {
		if _, text, err := resolveLimit(chk); err == nil {
			return text
		}
	}
	if chk.OtherMetric != "" {
		return chk.OtherMetric
	}
	return "n/a"
}

func compareNumeric(v float64, op string, limit float64) bool {
	switch op {
	case "lte":
		return v <= limit
	case "lt":
		return v < limit
	case "gte":
		return v >= limit
	case "gt":
		return v > limit
	case "eq":
		return nearlyEqual(v, limit)
	case "neq":
		return !nearlyEqual(v, limit)
	default:
		return false
	}
}

func compareRelational(left float64, op string, right float64) bool {
	switch op {
	case "eq_metric":
		return nearlyEqual(left, right)
	case "lte_metric":
		return left <= right
	case "gte_metric":
		return left >= right
	default:
		return false
	}
}

func nearlyEqual(a, b float64) bool {
	if a == b {
		return true
	}
	diff := math.Abs(a - b)
	scale := math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
	return diff <= 1e-9*scale
}

func observedForAllPass(op string, vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	switch op {
	case "lte", "lt":
		m := vals[0]
		for _, v := range vals[1:] {
			if v > m {
				m = v
			}
		}
		return m
	case "gte", "gt":
		m := vals[0]
		for _, v := range vals[1:] {
			if v < m {
				m = v
			}
		}
		return m
	default:
		return vals[0]
	}
}

func aggregate(vals []float64, mode string) float64 {
	if len(vals) == 0 {
		return 0
	}
	switch mode {
	case "max":
		m := vals[0]
		for _, v := range vals[1:] {
			if v > m {
				m = v
			}
		}
		return m
	case "min":
		m := vals[0]
		for _, v := range vals[1:] {
			if v < m {
				m = v
			}
		}
		return m
	case "mean":
		sum := 0.0
		for _, v := range vals {
			sum += v
		}
		return sum / float64(len(vals))
	case "all":
		return vals[0]
	default: // median
		sorted := append([]float64(nil), vals...)
		sort.Float64s(sorted)
		mid := len(sorted) / 2
		if len(sorted)%2 == 1 {
			return sorted[mid]
		}
		return (sorted[mid-1] + sorted[mid]) / 2
	}
}

func violationStatus(severity string) Status {
	if severity == "soft" {
		return StatusWarn
	}
	return StatusFail
}

func formatNumber(v float64) string {
	if v == 0 {
		return "0"
	}
	if math.IsNaN(v) {
		return "NaN"
	}
	if math.IsInf(v, 0) {
		return "Inf"
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	return strconv.FormatFloat(v, 'g', 8, 64)
}

// Status is a single budget check verdict.
type Status string

const (
	StatusPass Status = "PASS"
	StatusWarn Status = "WARN"
	StatusFail Status = "FAIL"
	StatusSkip Status = "SKIP"
)

type Result struct {
	Status      Status
	Severity    string
	Kind        string
	CheckID     string
	Scenario    string
	Metric      string
	Op          string
	Observed    string
	Limit       string
	Aggregation string
	Samples     int
	Detail      string
}

type Report struct {
	Profile      string
	Records      int
	Ignored      int
	FailSoft     bool
	Results      []Result
	Passed       int
	Warnings     int
	Skipped      int
	HardFailures int
}

func (r *Report) add(res Result) {
	r.Results = append(r.Results, res)
}

func (r *Report) finalize() {
	for _, res := range r.Results {
		switch res.Status {
		case StatusPass:
			r.Passed++
		case StatusWarn:
			r.Warnings++
		case StatusSkip:
			r.Skipped++
		case StatusFail:
			r.HardFailures++
		}
	}
}

func (r Report) Failed() bool {
	return r.HardFailures > 0 || (r.FailSoft && r.Warnings > 0)
}

func (r Report) Print(w io.Writer) {
	for _, res := range r.Results {
		name := res.Scenario
		if res.Metric != "(record)" {
			name += "." + res.Metric
		}
		line := fmt.Sprintf("[%s] %s %s %s: op=%s observed=%s limit=%s", res.Status, res.Severity, res.Kind, name, res.Op, res.Observed, res.Limit)
		if res.Aggregation != "" {
			line += fmt.Sprintf(" aggregation=%s", res.Aggregation)
		}
		if res.Samples > 0 {
			line += fmt.Sprintf(" samples=%d", res.Samples)
		}
		if res.Detail != "" {
			line += " (" + res.Detail + ")"
		}
		_, _ = fmt.Fprintln(w, line)
	}
	verdict := "PASS"
	if r.Failed() {
		verdict = "FAIL"
	}
	fmt.Fprintf(w, "benchmark-budgets: profile=%s records=%d ignored=%d checks=%d passed=%d warnings=%d failures=%d skipped=%d\n",
		r.Profile, r.Records, r.Ignored, len(r.Results), r.Passed, r.Warnings, r.HardFailures, r.Skipped)
	if r.Failed() {
		fmt.Fprintf(w, "benchmark-budgets: %s (%d hard failure(s), %d soft warning(s), fail-soft=%t)\n", verdict, r.HardFailures, r.Warnings, r.FailSoft)
	} else {
		fmt.Fprintf(w, "benchmark-budgets: %s (%d hard failure(s), %d soft warning(s))\n", verdict, r.HardFailures, r.Warnings)
	}
}
