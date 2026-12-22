package contracts

// Consolidated evaluator parity, golden, and JSON-contract tests (G7.5).
//
// These tests pin the deterministic report from Evaluate across the fixture
// classes that the extraction inventory calls out: compatible and breaking
// contract changes, malformed inputs, null handling, and statistical drift.
// Golden files under testdata/eval_parity are full schemaVersion-1 report
// documents; the JSON-contract test additionally validates the document shape,
// reason codes, explicit nulls, ordering, evaluation key, and determinism
// independently of the goldens.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const evalParityGoldenRoot = "testdata/eval_parity"

const malformedParityContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "malformed-parity",
  "format": {"type": "csv", "compression": "none"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"}
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "none"},
  "expectations": {"recordCount": {"min": 1, "max": 10}}
}`

const nullParityContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "null-parity",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "category", "type": "string", "required": false, "nullable": true},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "required_note", "type": "string"}
    ],
    "primaryKey": ["id"],
    "uniqueKeys": [{"name": "category_uk", "fields": ["category"]}]
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "recordCount": {"min": 1, "max": 10},
    "maxNullRatio": 0.2,
    "fieldExpectations": {"category": {"maxNullRatio": 0.2}}
  }
}`

const nullCSVParityContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "null-csv-parity",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"},
      {"name": "score", "type": "float64", "required": false, "nullable": true},
      {"name": "count", "type": "int64", "required": false, "nullable": false}
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "maxNullRatio": 0.25,
    "fieldExpectations": {"count": {"maxNullRatio": 0.4}}
  }
}`

const evalKeyParityContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "key-parity",
  "format": {"type": "jsonl"},
  "schema": {"fields": [{"name": "id", "type": "int64"}]},
  "compatibility": {"mode": "none"},
  "expectations": {}
}`

type evalParityCase struct {
	Name       string
	Input      Input
	GoldenFile string
}

func evalParityFixedTime() time.Time {
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
}

func evalParityFixedRevision() client.DatasetRevisionRef {
	return client.DatasetRevisionRef{
		Repo: "parity", Ref: "master", Kind: "branch",
		Commit: "c111111111111111", Branch: "master",
	}
}

func evalParityFixedInput(doc *client.DatasetContract, hash, glob string, files ...FileSource) Input {
	return Input{
		Contract:       doc,
		ContractRef:    client.ContractRef{Name: doc.Name, Version: 1, Hash: hash},
		Revision:       evalParityFixedRevision(),
		PathGlob:       glob,
		EvaluationTime: evalParityFixedTime(),
		Files:          files,
	}
}

func malformedParityUnreadableFile() FileSource {
	return FileSource{
		Path: "b-missing.csv",
		Size: 12,
		Read: func() ([]byte, error) { return nil, errors.New("simulated read failure") },
	}
}

func malformedParityInput(t *testing.T) Input {
	t.Helper()
	doc := mustContract(t, malformedParityContractJSON)
	return evalParityFixedInput(doc, strings.Repeat("d", 64), "/*",
		fileSource("a-parse.csv", "id,name\n1,alpha\nbroken\n"),
		malformedParityUnreadableFile(),
		fileSource("c-magic.csv", string([]byte{0x1f, 0x8b, 0x08, 0x00})),
		fileSource("d-notes.txt", "id,name\n1,alpha\n"),
	)
}

func noMatchingParityInput(t *testing.T) Input {
	t.Helper()
	doc := mustContract(t, malformedParityContractJSON)
	return evalParityFixedInput(doc, strings.Repeat("d", 64), "/*.csv",
		fileSource("notes.txt", "id,name\n1,alpha\n"),
	)
}

func nullParityInput(t *testing.T) Input {
	t.Helper()
	doc := mustContract(t, nullParityContractJSON)
	rows := strings.Join([]string{
		`{"id":1,"category":"A","score":1.5,"required_note":"ok"}`,
		`{"id":2,"category":null,"score":null,"required_note":"ok"}`,
		`{"id":3,"category":"A","score":2.5,"required_note":null}`,
		`{"id":4,"category":"B","score":null,"required_note":"ok"}`,
	}, "\n") + "\n"
	return evalParityFixedInput(doc, strings.Repeat("e", 64), "/*.jsonl",
		fileSource("data.jsonl", rows))
}

func nullCSVParityInput(t *testing.T) Input {
	t.Helper()
	doc := mustContract(t, nullCSVParityContractJSON)
	rows := "id,name,score,count\n1,alpha,,\n2,,1.5,2\n"
	return evalParityFixedInput(doc, strings.Repeat("f", 64), "/*.csv",
		fileSource("data.csv", rows))
}

func unavailableParityInput() Input {
	return Input{
		ContractRef:    client.ContractRef{Name: "missing", Version: 1, Hash: strings.Repeat("c", 64)},
		Revision:       evalParityFixedRevision(),
		PathGlob:       "/*.jsonl",
		EvaluationTime: evalParityFixedTime(),
	}
}

func evalParityCases(t *testing.T) []evalParityCase {
	t.Helper()
	manifest := loadContractFixtureManifest(t)
	wantFixtureIDs := []string{
		"conformance-pass-orders-v1",
		"conformance-fail-orders-v1",
		"compatibility-backward-compatible",
		"compatibility-backward-breaking",
		"drift-schema-and-distribution",
		"drift-missing-baseline",
	}
	want := map[string]bool{}
	for _, id := range wantFixtureIDs {
		want[id] = true
	}
	seen := map[string]bool{}
	cases := make([]evalParityCase, 0, len(manifest.Cases)+4)
	for _, tc := range manifest.Cases {
		if tc.Kind != "evaluate" {
			continue
		}
		name := "fixture-" + tc.ID
		cases = append(cases, evalParityCase{
			Name:       name,
			Input:      fixtureEvaluationInput(t, tc),
			GoldenFile: name + ".json",
		})
		seen[tc.ID] = true
	}
	for _, id := range wantFixtureIDs {
		if !seen[id] {
			t.Fatalf("contract fixture manifest missing evaluate case %q", id)
		}
	}
	cases = append(cases,
		evalParityCase{Name: "malformed-files", Input: malformedParityInput(t), GoldenFile: "malformed-files.json"},
		evalParityCase{Name: "no-matching-files", Input: noMatchingParityInput(t), GoldenFile: "no-matching-files.json"},
		evalParityCase{Name: "null-jsonl", Input: nullParityInput(t), GoldenFile: "null-jsonl.json"},
		evalParityCase{Name: "null-csv-empty", Input: nullCSVParityInput(t), GoldenFile: "null-csv-empty.json"},
	)
	return cases
}

func loadEvalParityGolden(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(evalParityGoldenRoot, filepath.FromSlash(file)))
	if err != nil {
		t.Fatalf("read eval parity golden %s: %v", file, err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatalf("compact eval parity golden %s: %v", file, err)
	}
	return compact.String()
}

func TestEvaluateParityGoldens(t *testing.T) {
	for _, tc := range evalParityCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			report := Evaluate(tc.Input)
			got, err := json.Marshal(report)
			if err != nil {
				t.Fatalf("marshal report: %v", err)
			}
			golden := loadEvalParityGolden(t, tc.GoldenFile)
			if strings.Count(golden, "__EVALUATION_KEY__") != 1 {
				t.Fatalf("golden %s must contain exactly one __EVALUATION_KEY__ placeholder", tc.GoldenFile)
			}
			want := strings.Replace(golden, "__EVALUATION_KEY__", evalParityExpectedReportKey(t, tc.Input), 1)
			if string(got) != want {
				t.Fatalf("report drifted from %s:\n got: %s\nwant: %s", tc.GoldenFile, got, want)
			}
		})
	}
}

func evalParityExpectedReportKey(t *testing.T, in Input) string {
	t.Helper()
	options := ""
	if !in.EvaluationTime.IsZero() {
		options = "evaluationTime=" + in.EvaluationTime.UTC().Format(time.RFC3339Nano)
	}
	baselineIdentity := "none"
	if in.BaselineRevision != nil {
		baselineIdentity = "revision:" + in.BaselineRevision.Revision.Repo + "@" + in.BaselineRevision.Revision.Commit
	}
	if in.BaselineContractRef != nil {
		baselineIdentity += "|contract:" + in.BaselineContractRef.Name + "@" +
			strconv.Itoa(in.BaselineContractRef.Version) + ":" + in.BaselineContractRef.Hash
	}
	return evalParityIndependentKey(KeyInput{
		ContractHash:   in.ContractRef.Hash,
		RevisionCommit: in.Revision.Commit,
		PathGlob:       in.PathGlob,
		Baseline:       baselineIdentity,
		Options:        options,
	})
}

// ---- report JSON contract validation ----

var (
	evalParityFindingCodes = map[string]bool{
		"format_missing_extensions":      true,
		"format_unreadable":              true,
		"format_dialect_mismatch":        true,
		"format_parse_error":             true,
		"schema_missing_field":           true,
		"schema_unexpected_field":        true,
		"schema_type_mismatch":           true,
		"schema_null_violation":          true,
		"schema_constraint_violation":    true,
		"schema_key_violation":           true,
		"schema_reference_violation":     true,
		"compatibility_baseline_missing": true,
		"compatibility_format_changed":   true,
		"compatibility_breaking":         true,
		"expectation_failed":             true,
		"expectation_unavailable":        true,
		"expectation_freshness_failed":   true,
		"drift_baseline_unavailable":     true,
		"drift_schema_added_field":       true,
		"drift_schema_removed_field":     true,
		"drift_schema_type_changed":      true,
		"drift_null_ratio_changed":       true,
		"drift_distinct_ratio_changed":   true,
		"drift_mean_shift":               true,
		"drift_distribution_shift":       true,
	}
	evalParityGapCodes = map[string]bool{
		"no_matching_files":     true,
		"format_unreadable":     true,
		"schema_unreadable":     true,
		"baseline_unavailable":  true,
		"evaluation_truncated":  true,
		"evaluator_unavailable": true,
	}
	evalParityMetricNames = map[string]bool{
		"nullRatio":               true,
		"duplicateRatio":          true,
		"rowReduction":            true,
		"embeddingDimensionality": true,
		"distinctRatio":           true,
		"mean":                    true,
		"psi":                     true,
		"addedCategories":         true,
		"removedCategories":       true,
		"categoryShareDelta":      true,
	}
	evalParityModelMetricNames = map[string]bool{
		"accuracy": true, "precision": true, "recall": true, "f1": true,
	}
	evalParityTopLevelAllowed = map[string]bool{
		"schemaVersion": true, "contract": true, "revision": true, "pathGlob": true,
		"baseline": true, "evaluatedAt": true, "evaluationKey": true, "outcome": true,
		"checks": true, "findings": true, "metrics": true, "profile": true,
		"gaps": true, "complete": true, "truncated": true,
	}
	evalParityTopLevelRequired = []string{
		"schemaVersion", "contract", "revision", "pathGlob", "baseline",
		"evaluatedAt", "outcome", "checks", "findings", "metrics", "gaps",
		"complete", "truncated",
	}
	evalParityTopLevelOrder = []string{
		"schemaVersion", "contract", "revision", "pathGlob", "baseline",
		"evaluatedAt", "evaluationKey", "outcome", "checks", "findings",
		"metrics", "profile", "gaps", "complete", "truncated",
	}
	evalParityCheckKinds = []string{"format", "schema", "compatibility", "expectations", "drift"}
	evalParityOutcomes   = map[string]bool{"pass": true, "warn": true, "fail": true, "unavailable": true}
	evalParitySeverities = map[string]int{"breaking": 0, "warning": 1, "info": 2}
	evalParityHashRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	evalParityCommitRE   = regexp.MustCompile(`^[0-9a-f]{16}$`)
	evalParityCodeRE     = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)
)

func evalParityDecodeObject(t *testing.T, label string, raw []byte) map[string]json.RawMessage {
	t.Helper()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		t.Fatalf("%s is not a JSON object: %s", label, trimmed)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		t.Fatalf("%s: decode object: %v", label, err)
	}
	if obj == nil {
		t.Fatalf("%s is not a JSON object: %s", label, trimmed)
	}
	return obj
}

func evalParityDecodeArray(t *testing.T, label string, raw []byte) []json.RawMessage {
	t.Helper()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		t.Fatalf("%s is not a JSON array: %s", label, trimmed)
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		t.Fatalf("%s: decode array: %v", label, err)
	}
	if arr == nil {
		t.Fatalf("%s is a null array: %s", label, trimmed)
	}
	return arr
}

func evalParityRequireKeys(t *testing.T, label string, obj map[string]json.RawMessage, allowed map[string]bool, required ...string) {
	t.Helper()
	for key := range obj {
		if !allowed[key] {
			t.Fatalf("%s has unexpected JSON field %q", label, key)
		}
	}
	for _, key := range required {
		if _, ok := obj[key]; !ok {
			t.Fatalf("%s missing required JSON field %q", label, key)
		}
	}
}

func evalParityDecodeString(t *testing.T, label string, raw []byte) string {
	t.Helper()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		t.Fatalf("%s is not a JSON string: %s", label, trimmed)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		t.Fatalf("%s: decode string: %v", label, err)
	}
	return s
}

func evalParityDecodeBool(t *testing.T, label string, raw []byte) bool {
	t.Helper()
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) != "true" && string(trimmed) != "false" {
		t.Fatalf("%s is not a JSON boolean: %s", label, trimmed)
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err != nil {
		t.Fatalf("%s: decode boolean: %v", label, err)
	}
	return b
}

func evalParityNullPaths(t *testing.T, label string, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("%s: decode JSON tree: %v", label, err)
	}
	var paths []string
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case nil:
			paths = append(paths, path)
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				child := k
				if path != "" {
					child = path + "." + k
				}
				walk(child, x[k])
			}
		case []any:
			for i, item := range x {
				walk(fmt.Sprintf("%s[%d]", path, i), item)
			}
		}
	}
	walk("", value)
	return paths
}

func evalParityTopLevelKeyOrder(t *testing.T, label string, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		t.Fatalf("%s: decode token: %v", label, err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		t.Fatalf("%s: top-level value is not an object", label)
	}
	var keys []string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			t.Fatalf("%s: decode key: %v", label, err)
		}
		key, ok := keyTok.(string)
		if !ok {
			t.Fatalf("%s: non-string top-level key %v", label, keyTok)
		}
		keys = append(keys, key)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatalf("%s: decode value for %q: %v", label, key, err)
		}
	}
	if _, err := dec.Token(); err != nil {
		t.Fatalf("%s: consume object close: %v", label, err)
	}
	return keys
}

func evalParityValidateContractRef(t *testing.T, label string, raw []byte) client.ContractRef {
	t.Helper()
	allowed := map[string]bool{"name": true, "version": true, "hash": true}
	obj := evalParityDecodeObject(t, label, raw)
	evalParityRequireKeys(t, label, obj, allowed, "name", "version", "hash")
	var ref client.ContractRef
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatalf("%s: decode contract ref: %v", label, err)
	}
	if ref.Name == "" || len(ref.Name) > 64 {
		t.Fatalf("%s: contract name %q out of bounds", label, ref.Name)
	}
	if ref.Version < 1 {
		t.Fatalf("%s: contract version %d < 1", label, ref.Version)
	}
	if !evalParityHashRE.MatchString(ref.Hash) {
		t.Fatalf("%s: contract hash %q is not 64 lowercase hex digits", label, ref.Hash)
	}
	return ref
}

func evalParityValidateRevisionRef(t *testing.T, label string, raw []byte) client.DatasetRevisionRef {
	t.Helper()
	allowed := map[string]bool{
		"repo": true, "ref": true, "kind": true, "commit": true, "branch": true, "tag": true,
	}
	obj := evalParityDecodeObject(t, label, raw)
	evalParityRequireKeys(t, label, obj, allowed, "repo", "ref", "kind", "commit")
	var rev client.DatasetRevisionRef
	if err := json.Unmarshal(raw, &rev); err != nil {
		t.Fatalf("%s: decode revision ref: %v", label, err)
	}
	if rev.Repo == "" || rev.Ref == "" {
		t.Fatalf("%s: revision repo/ref must be non-empty: %+v", label, rev)
	}
	if rev.Kind != "commit" && rev.Kind != "branch" && rev.Kind != "tag" {
		t.Fatalf("%s: revision kind %q is invalid", label, rev.Kind)
	}
	if !evalParityCommitRE.MatchString(rev.Commit) {
		t.Fatalf("%s: revision commit %q is not 16 lowercase hex digits", label, rev.Commit)
	}
	return rev
}

func evalParityValidateBaseline(t *testing.T, label string, raw []byte) *client.ContractBaseline {
	t.Helper()
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return nil
	}
	allowed := map[string]bool{"kind": true, "revision": true, "contract": true, "reason": true}
	obj := evalParityDecodeObject(t, label, raw)
	evalParityRequireKeys(t, label, obj, allowed, "kind")
	var baseline client.ContractBaseline
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatalf("%s: decode baseline: %v", label, err)
	}
	if baseline.Kind != "revision" && baseline.Kind != "contract" {
		t.Fatalf("%s: baseline kind %q is invalid", label, baseline.Kind)
	}
	if baseline.Kind == "revision" && baseline.Revision == nil {
		t.Fatalf("%s: revision baseline has no revision", label)
	}
	if baseline.Kind == "contract" && baseline.Contract == nil {
		t.Fatalf("%s: contract baseline has no contract", label)
	}
	if len(baseline.Reason) > 512 {
		t.Fatalf("%s: baseline reason exceeds 512 bytes", label)
	}
	if baseline.Revision != nil {
		if rawRev, ok := obj["revision"]; ok {
			rev := evalParityValidateRevisionRef(t, label+".revision", rawRev)
			if rev != *baseline.Revision {
				t.Fatalf("%s: baseline revision mismatch", label)
			}
		}
	}
	if baseline.Contract != nil {
		if rawContract, ok := obj["contract"]; ok {
			ref := evalParityValidateContractRef(t, label+".contract", rawContract)
			if ref != *baseline.Contract {
				t.Fatalf("%s: baseline contract mismatch", label)
			}
		}
	}
	return &baseline
}

func evalParityValidateEvidence(t *testing.T, label string, raw []byte) {
	t.Helper()
	allowed := map[string]bool{
		"baselineCommit": true, "metric": true, "baselineValue": true,
		"observedValue": true, "threshold": true, "sampleSize": true,
	}
	obj := evalParityDecodeObject(t, label, raw)
	evalParityRequireKeys(t, label, obj, allowed)
	if rawMetric, ok := obj["metric"]; ok {
		_ = evalParityDecodeString(t, label+".metric", rawMetric)
	}
	if rawCommit, ok := obj["baselineCommit"]; ok {
		_ = evalParityDecodeString(t, label+".baselineCommit", rawCommit)
	}
	if rawThreshold, ok := obj["threshold"]; ok {
		var threshold float64
		if err := json.Unmarshal(rawThreshold, &threshold); err != nil {
			t.Fatalf("%s.threshold is not a number: %s", label, rawThreshold)
		}
	}
	if rawSample, ok := obj["sampleSize"]; ok {
		var sample int
		if err := json.Unmarshal(rawSample, &sample); err != nil || sample < 0 {
			t.Fatalf("%s.sampleSize is not a non-negative integer: %s", label, rawSample)
		}
	}
}

func evalParityFindingCmp(a, b client.ContractFinding) int {
	if ar, br := evalParitySeverities[a.Severity], evalParitySeverities[b.Severity]; ar != br {
		if ar < br {
			return -1
		}
		return 1
	}
	for _, pair := range [][2]string{
		{a.Kind, b.Kind}, {a.Code, b.Code}, {a.Subject, b.Subject}, {a.Message, b.Message},
	} {
		if pair[0] != pair[1] {
			if pair[0] < pair[1] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func evalParityMetricCmp(a, b client.ContractMetric) int {
	for _, pair := range [][2]string{
		{a.Name, b.Name}, {a.Field, b.Field}, {a.Kind, b.Kind},
	} {
		if pair[0] != pair[1] {
			if pair[0] < pair[1] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func evalParityValidateReportShape(t *testing.T, label string, raw []byte) client.ContractReport {
	t.Helper()
	for _, path := range evalParityNullPaths(t, label, raw) {
		if path != "baseline" {
			t.Fatalf("%s: unexpected JSON null at %s", label, path)
		}
	}

	// Top-level field order is stable for the wire contract.
	keys := evalParityTopLevelKeyOrder(t, label, raw)
	wantKeys := make([]string, 0, len(evalParityTopLevelOrder))
	for _, key := range evalParityTopLevelOrder {
		if key == "evaluationKey" || key == "profile" {
			continue
		}
		wantKeys = append(wantKeys, key)
	}
	if len(keys) != len(wantKeys) && len(keys) != len(wantKeys)+1 && len(keys) != len(wantKeys)+2 {
		t.Fatalf("%s: top-level key count %d (keys=%v)", label, len(keys), keys)
	}
	prevIdx := -1
	for _, key := range keys {
		idx := -1
		for i, want := range evalParityTopLevelOrder {
			if want == key {
				idx = i
				break
			}
		}
		if idx < 0 || idx <= prevIdx {
			t.Fatalf("%s: top-level key order is not stable: %v", label, keys)
		}
		prevIdx = idx
	}

	obj := evalParityDecodeObject(t, label, raw)
	evalParityRequireKeys(t, label, obj, evalParityTopLevelAllowed, evalParityTopLevelRequired...)

	var report client.ContractReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("%s: decode report: %v", label, err)
	}
	if report.SchemaVersion != 1 {
		t.Fatalf("%s: schemaVersion = %d", label, report.SchemaVersion)
	}
	evalParityValidateContractRef(t, label+".contract", obj["contract"])
	evalParityValidateRevisionRef(t, label+".revision", obj["revision"])
	if report.PathGlob == "" || len(report.PathGlob) > 512 {
		t.Fatalf("%s: pathGlob %q out of bounds", label, report.PathGlob)
	}
	evalParityValidateBaseline(t, label+".baseline", obj["baseline"])
	if _, err := time.Parse(time.RFC3339Nano, report.EvaluatedAt); err != nil {
		t.Fatalf("%s: evaluatedAt %q is not RFC3339Nano: %v", label, report.EvaluatedAt, err)
	}
	if !evalParityOutcomes[report.Outcome] {
		t.Fatalf("%s: outcome %q is invalid", label, report.Outcome)
	}
	if rawKey, ok := obj["evaluationKey"]; ok {
		key := evalParityDecodeString(t, label+".evaluationKey", rawKey)
		if !evalParityHashRE.MatchString(key) {
			t.Fatalf("%s: evaluationKey %q is not 64 lowercase hex digits", label, key)
		}
		if key != report.EvaluationKey {
			t.Fatalf("%s: evaluationKey mismatch", label)
		}
	} else {
		if report.EvaluationKey != "" {
			t.Fatalf("%s: evaluationKey present in struct but absent from JSON", label)
		}
		if len(report.Checks) != 0 {
			t.Fatalf("%s: report without evaluationKey must be the nil-contract unavailable report: checks=%+v", label, report.Checks)
		}
		sawUnavailableGap := false
		for _, gap := range report.Gaps {
			if gap.Code == "evaluator_unavailable" {
				sawUnavailableGap = true
			}
		}
		if !sawUnavailableGap {
			t.Fatalf("%s: report without evaluationKey lacks evaluator_unavailable gap: %+v", label, report.Gaps)
		}
	}

	if rawChecks, ok := obj["checks"]; ok {
		checks := evalParityDecodeArray(t, label+".checks", rawChecks)
		if len(checks) != 0 && len(checks) != len(evalParityCheckKinds) {
			t.Fatalf("%s: checks length = %d, want 0 or %d", label, len(checks), len(evalParityCheckKinds))
		}
		if len(checks) == 0 && report.Outcome != "unavailable" {
			t.Fatalf("%s: empty checks with outcome %q", label, report.Outcome)
		}
		checkAllowed := map[string]bool{
			"kind": true, "status": true, "required": true, "findings": true, "summary": true,
		}
		for i, rawCheck := range checks {
			checkLabel := fmt.Sprintf("%s.checks[%d]", label, i)
			checkObj := evalParityDecodeObject(t, checkLabel, rawCheck)
			evalParityRequireKeys(t, checkLabel, checkObj, checkAllowed, "kind", "status", "required")
			var check client.ContractCheckResult
			if err := json.Unmarshal(rawCheck, &check); err != nil {
				t.Fatalf("%s: decode check: %v", checkLabel, err)
			}
			if check.Kind != evalParityCheckKinds[i] {
				t.Fatalf("%s: check kind %q at index %d", checkLabel, check.Kind, i)
			}
			switch check.Status {
			case "passed", "failed", "warning", "skipped", "unavailable":
			default:
				t.Fatalf("%s: check status %q is invalid", checkLabel, check.Status)
			}
			if check.Findings < 0 {
				t.Fatalf("%s: negative findings %d", checkLabel, check.Findings)
			}
			if len(check.Summary) > 1024 {
				t.Fatalf("%s: summary too long", checkLabel)
			}
			if check.Summary != "" {
				wantSummary := fmt.Sprintf("%s %s (findings=%d)", check.Kind, check.Status, check.Findings)
				if check.Summary != wantSummary {
					t.Fatalf("%s: summary = %q, want %q", checkLabel, check.Summary, wantSummary)
				}
			}
		}
		if len(checks) == len(evalParityCheckKinds) {
			findingKind := func(kind string) string {
				if kind == "expectations" {
					return "expectation"
				}
				return kind
			}
			for _, check := range report.Checks {
				count := 0
				for _, finding := range report.Findings {
					if finding.Kind == findingKind(check.Kind) {
						count++
					}
				}
				if check.Findings != count {
					t.Fatalf("%s: check %s findings = %d, want %d", label, check.Kind, check.Findings, count)
				}
			}
		}
	}

	findings := evalParityDecodeArray(t, label+".findings", obj["findings"])
	if len(findings) > 4096 {
		t.Fatalf("%s: findings length %d exceeds 4096", label, len(findings))
	}
	findingAllowed := map[string]bool{
		"code": true, "kind": true, "severity": true, "subject": true, "field": true,
		"path": true, "message": true, "expected": true, "actual": true, "evidence": true,
	}
	findingKinds := map[string]bool{
		"format": true, "schema": true, "compatibility": true, "expectation": true, "drift": true,
	}
	for i, rawFinding := range findings {
		findingLabel := fmt.Sprintf("%s.findings[%d]", label, i)
		findingObj := evalParityDecodeObject(t, findingLabel, rawFinding)
		evalParityRequireKeys(t, findingLabel, findingObj, findingAllowed, "code", "kind", "severity", "subject", "message")
		var finding client.ContractFinding
		if err := json.Unmarshal(rawFinding, &finding); err != nil {
			t.Fatalf("%s: decode finding: %v", findingLabel, err)
		}
		if !evalParityCodeRE.MatchString(finding.Code) || !evalParityFindingCodes[finding.Code] {
			t.Fatalf("%s: unknown finding code %q", findingLabel, finding.Code)
		}
		if !findingKinds[finding.Kind] {
			t.Fatalf("%s: finding kind %q is invalid", findingLabel, finding.Kind)
		}
		if _, ok := evalParitySeverities[finding.Severity]; !ok {
			t.Fatalf("%s: finding severity %q is invalid", findingLabel, finding.Severity)
		}
		if len(finding.Subject) == 0 || len(finding.Subject) > 512 {
			t.Fatalf("%s: finding subject %q out of bounds", findingLabel, finding.Subject)
		}
		if len(finding.Field) > 256 || len(finding.Path) > 512 {
			t.Fatalf("%s: finding field/path out of bounds", findingLabel)
		}
		if len(finding.Message) == 0 || len(finding.Message) > 1024 {
			t.Fatalf("%s: finding message %q out of bounds", findingLabel, finding.Message)
		}
		if rawEvidence, ok := findingObj["evidence"]; ok {
			evalParityValidateEvidence(t, findingLabel+".evidence", rawEvidence)
		}
	}
	for i := 1; i < len(report.Findings); i++ {
		if evalParityFindingCmp(report.Findings[i-1], report.Findings[i]) > 0 {
			t.Fatalf("%s: findings are not sorted at index %d: %+v then %+v", label, i, report.Findings[i-1], report.Findings[i])
		}
	}

	metrics := evalParityDecodeArray(t, label+".metrics", obj["metrics"])
	if len(metrics) > 4096 {
		t.Fatalf("%s: metrics length %d exceeds 4096", label, len(metrics))
	}
	metricAllowed := map[string]bool{
		"name": true, "kind": true, "field": true, "baseline": true, "current": true,
		"delta": true, "threshold": true, "status": true,
	}
	metricKinds := map[string]bool{
		"count": true, "ratio": true, "mean": true, "min": true, "max": true,
		"psi": true, "delta": true, "bool": true,
	}
	for i, rawMetric := range metrics {
		metricLabel := fmt.Sprintf("%s.metrics[%d]", label, i)
		metricObj := evalParityDecodeObject(t, metricLabel, rawMetric)
		evalParityRequireKeys(t, metricLabel, metricObj, metricAllowed, "name", "kind", "status")
		var metric client.ContractMetric
		if err := json.Unmarshal(rawMetric, &metric); err != nil {
			t.Fatalf("%s: decode metric: %v", metricLabel, err)
		}
		validName := evalParityMetricNames[metric.Name]
		if strings.HasPrefix(metric.Name, "modelEvaluation.") {
			validName = evalParityModelMetricNames[strings.TrimPrefix(metric.Name, "modelEvaluation.")]
		}
		if !validName {
			t.Fatalf("%s: unknown metric name %q", metricLabel, metric.Name)
		}
		if !metricKinds[metric.Kind] {
			t.Fatalf("%s: metric kind %q is invalid", metricLabel, metric.Kind)
		}
		if metric.Status != "ok" && metric.Status != "warning" && metric.Status != "breaking" && metric.Status != "unavailable" {
			t.Fatalf("%s: metric status %q is invalid", metricLabel, metric.Status)
		}
		if len(metric.Field) > 256 {
			t.Fatalf("%s: metric field too long", metricLabel)
		}
	}
	for i := 1; i < len(report.Metrics); i++ {
		if evalParityMetricCmp(report.Metrics[i-1], report.Metrics[i]) > 0 {
			t.Fatalf("%s: metrics are not sorted at index %d: %+v then %+v", label, i, report.Metrics[i-1], report.Metrics[i])
		}
	}

	if rawProfile, ok := obj["profile"]; ok {
		profileAllowed := map[string]bool{
			"files": true, "records": true, "bytes": true, "fields": true, "truncated": true,
		}
		profileObj := evalParityDecodeObject(t, label+".profile", rawProfile)
		evalParityRequireKeys(t, label+".profile", profileObj, profileAllowed, "files", "records", "bytes", "fields", "truncated")
		profileFields := evalParityDecodeArray(t, label+".profile.fields", profileObj["fields"])
		if len(profileFields) > 2048 {
			t.Fatalf("%s: profile fields %d exceeds 2048", label, len(profileFields))
		}
		fieldAllowed := map[string]bool{
			"name": true, "present": true, "observedType": true, "nullCount": true,
			"nullRatio": true, "distinctCount": true, "distinctTruncated": true,
			"minimum": true, "maximum": true, "mean": true,
		}
		var profile client.ContractProfile
		if err := json.Unmarshal(rawProfile, &profile); err != nil {
			t.Fatalf("%s: decode profile: %v", label, err)
		}
		if profile.Files < 0 || profile.Records < 0 || profile.Bytes < 0 {
			t.Fatalf("%s: negative profile counters: %+v", label, profile)
		}
		for i, rawField := range profileFields {
			fieldLabel := fmt.Sprintf("%s.profile.fields[%d]", label, i)
			fieldObj := evalParityDecodeObject(t, fieldLabel, rawField)
			evalParityRequireKeys(t, fieldLabel, fieldObj, fieldAllowed, "name", "present")
			if fp, ok := fieldObj["nullRatio"]; ok {
				var ratio float64
				if err := json.Unmarshal(fp, &ratio); err != nil || math.IsNaN(ratio) || ratio < 0 || ratio > 1 {
					t.Fatalf("%s: nullRatio %s out of bounds", fieldLabel, fp)
				}
			}
			var field client.ContractFieldProfile
			if err := json.Unmarshal(rawField, &field); err != nil {
				t.Fatalf("%s: decode field profile: %v", fieldLabel, err)
			}
			if len(field.Name) > 256 || len(field.ObservedType) > 64 || field.NullCount < 0 || field.DistinctCount < 0 {
				t.Fatalf("%s: field profile out of bounds: %+v", fieldLabel, field)
			}
		}
	}
	if _, ok := obj["checks"]; ok && len(report.Checks) == len(evalParityCheckKinds) {
		if report.Checks[1].Status == "passed" {
			if _, ok := obj["profile"]; !ok {
				t.Fatalf("%s: passed schema check must include profile", label)
			}
		}
	}

	gaps := evalParityDecodeArray(t, label+".gaps", obj["gaps"])
	if len(gaps) > 256 {
		t.Fatalf("%s: gaps length %d exceeds 256", label, len(gaps))
	}
	gapAllowed := map[string]bool{"code": true, "subject": true, "message": true}
	seenGaps := map[string]bool{}
	for i, rawGap := range gaps {
		gapLabel := fmt.Sprintf("%s.gaps[%d]", label, i)
		gapObj := evalParityDecodeObject(t, gapLabel, rawGap)
		evalParityRequireKeys(t, gapLabel, gapObj, gapAllowed, "code", "subject", "message")
		var gap client.ContractGap
		if err := json.Unmarshal(rawGap, &gap); err != nil {
			t.Fatalf("%s: decode gap: %v", gapLabel, err)
		}
		if !evalParityCodeRE.MatchString(gap.Code) || !evalParityGapCodes[gap.Code] {
			t.Fatalf("%s: unknown gap code %q", gapLabel, gap.Code)
		}
		if len(gap.Subject) > 512 || len(gap.Message) > 1024 {
			t.Fatalf("%s: gap field out of bounds", gapLabel)
		}
		key := gap.Code + "\x00" + gap.Subject
		if seenGaps[key] {
			t.Fatalf("%s: duplicate gap %s/%s", label, gap.Code, gap.Subject)
		}
		seenGaps[key] = true
	}

	complete := evalParityDecodeBool(t, label+".complete", obj["complete"])
	truncated := evalParityDecodeBool(t, label+".truncated", obj["truncated"])
	if complete != report.Complete || truncated != report.Truncated {
		t.Fatalf("%s: complete/truncated decoded mismatch", label)
	}
	if report.Complete != (len(report.Gaps) == 0 && !report.Truncated) {
		t.Fatalf("%s: complete=%t inconsistent with gaps=%d truncated=%t", label, report.Complete, len(report.Gaps), report.Truncated)
	}
	return report
}

func evalParityReports(t *testing.T) map[string]client.ContractReport {
	t.Helper()
	reports := map[string]client.ContractReport{}
	for _, tc := range evalParityCases(t) {
		reports[tc.Name] = Evaluate(tc.Input)
	}
	reports["unavailable-nil-contract"] = Evaluate(unavailableParityInput())
	reports["compatibility-contract-breaking"] = Evaluate(reportParityCompatInput(t))
	reports["drift-inline-baseline"] = Evaluate(evalParityDriftInlineInput(t))
	return reports
}

func evalParityDriftInlineInput(t *testing.T) Input {
	t.Helper()
	doc := mustContract(t, driftParityContract)
	in := driftParityInput(doc, driftParityFiles()...)
	in.BaselineRevision = &BaselineRevision{
		Revision: client.DatasetRevisionRef{
			Repo: "parity", Ref: "c000000000000000", Kind: "commit",
			Commit: "c000000000000000", Branch: "master",
		},
		Files: []FileSource{fileSource("base.jsonl", strings.Join([]string{
			`{"id":1,"category":"A","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":2,"category":"A","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":3,"category":"B","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":4,"category":"B","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":5,"category":"C","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":6,"category":"C","amount":10,"legacy":"x","note":"alpha"}`,
		}, "\n")+"\n")},
	}
	return in
}

func TestEvaluateReportJSONContract(t *testing.T) {
	reports := evalParityReports(t)
	names := make([]string, 0, len(reports))
	for name := range reports {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		report := reports[name]
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatalf("marshal report: %v", err)
			}
			decoded := evalParityValidateReportShape(t, name, raw)
			if decoded.EvaluationKey != report.EvaluationKey {
				t.Fatalf("%s: evaluationKey decode mismatch", name)
			}
		})
	}
}

// ---- evaluation key contract ----

func evalParityIndependentKey(k KeyInput) string {
	parts := []string{
		EvaluatorVersion, k.ContractHash, k.RevisionCommit, k.PathGlob, k.Baseline, k.Options,
	}
	h := sha256.New()
	for i, part := range parts {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestEvaluateReportEvaluationKeyContract(t *testing.T) {
	if EvaluatorVersion != "sandman.dataset-contract-evaluator.v1" {
		t.Fatalf("EvaluatorVersion = %q", EvaluatorVersion)
	}
	// Independently computed SHA-256 of the NUL-joined six-part identity input.
	const knownDigest = "ba3754b4916cab444d6f4fc22db73c46b4733995a31e4e52f02322f65be9eeb0"
	knownInput := KeyInput{
		ContractHash:   strings.Repeat("a", 64),
		RevisionCommit: "c111111111111111",
		PathGlob:       "/*.jsonl",
		Baseline:       "revision:orders@c000000000000000|contract:orders@1:" + strings.Repeat("b", 64),
		Options:        "evaluationTime=2026-01-02T03:04:05.123456789Z",
	}
	if got := EvaluationKey(knownInput); got != knownDigest {
		t.Fatalf("EvaluationKey known vector = %q, want %q", got, knownDigest)
	}
	baseKeyInput := KeyInput{
		ContractHash:   strings.Repeat("1", 64),
		RevisionCommit: "c111111111111111",
		PathGlob:       "/*.csv",
		Baseline:       "none",
		Options:        "",
	}
	keyInputs := []KeyInput{
		baseKeyInput,
		{ContractHash: strings.Repeat("2", 64), RevisionCommit: baseKeyInput.RevisionCommit, PathGlob: baseKeyInput.PathGlob, Baseline: baseKeyInput.Baseline, Options: baseKeyInput.Options},
		{ContractHash: baseKeyInput.ContractHash, RevisionCommit: "c222222222222222", PathGlob: baseKeyInput.PathGlob, Baseline: baseKeyInput.Baseline, Options: baseKeyInput.Options},
		{ContractHash: baseKeyInput.ContractHash, RevisionCommit: baseKeyInput.RevisionCommit, PathGlob: "/*.jsonl", Baseline: baseKeyInput.Baseline, Options: baseKeyInput.Options},
		{ContractHash: baseKeyInput.ContractHash, RevisionCommit: baseKeyInput.RevisionCommit, PathGlob: baseKeyInput.PathGlob, Baseline: "revision:orders@c000000000000000", Options: baseKeyInput.Options},
		{ContractHash: baseKeyInput.ContractHash, RevisionCommit: baseKeyInput.RevisionCommit, PathGlob: baseKeyInput.PathGlob, Baseline: baseKeyInput.Baseline, Options: "evaluationTime=2026-01-02T03:04:05Z"},
	}
	seenKeys := map[string]bool{}
	for i, input := range keyInputs {
		got := EvaluationKey(input)
		if want := evalParityIndependentKey(input); got != want {
			t.Fatalf("EvaluationKey input %d = %q, independent %q", i, got, want)
		}
		if seenKeys[got] {
			t.Fatalf("EvaluationKey input %d collides: %q", i, got)
		}
		seenKeys[got] = true
	}

	doc := mustContract(t, evalKeyParityContractJSON)
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	file := fileSource("data.jsonl", "{\"id\":1}\n")
	baseIn := Input{
		Contract:       doc,
		ContractRef:    client.ContractRef{Name: doc.Name, Version: 1, Hash: strings.Repeat("a", 64)},
		Revision:       evalParityFixedRevision(),
		PathGlob:       "/*.jsonl",
		EvaluationTime: at,
		Files:          []FileSource{file},
	}
	baseReport := Evaluate(baseIn)
	if baseReport.Outcome != "pass" || baseReport.EvaluationKey == "" {
		t.Fatalf("base key report = outcome %q key %q", baseReport.Outcome, baseReport.EvaluationKey)
	}
	if baseReport.EvaluatedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("evaluatedAt = %q, want %q", baseReport.EvaluatedAt, at.Format(time.RFC3339Nano))
	}
	wantBaseKey := evalParityIndependentKey(KeyInput{
		ContractHash:   baseIn.ContractRef.Hash,
		RevisionCommit: baseIn.Revision.Commit,
		PathGlob:       baseIn.PathGlob,
		Baseline:       "none",
		Options:        "evaluationTime=" + at.UTC().Format(time.RFC3339Nano),
	})
	if baseReport.EvaluationKey != wantBaseKey {
		t.Fatalf("report evaluation key = %q, want %q", baseReport.EvaluationKey, wantBaseKey)
	}

	// Same instant in a non-UTC zone uses the UTC RFC3339Nano value.
	localIn := baseIn
	localIn.EvaluationTime = at.In(time.FixedZone("parity+0530", 5*3600+30*60))
	localReport := Evaluate(localIn)
	if localReport.EvaluatedAt != baseReport.EvaluatedAt || localReport.EvaluationKey != baseReport.EvaluationKey {
		t.Fatalf("non-UTC evaluation time changed report identity: evaluatedAt=%q key=%q", localReport.EvaluatedAt, localReport.EvaluationKey)
	}

	// Zero EvaluationTime omits the options part; key stays clock-independent.
	noTimeIn := baseIn
	noTimeIn.EvaluationTime = time.Time{}
	noTimeReport := Evaluate(noTimeIn)
	wantNoTimeKey := evalParityIndependentKey(KeyInput{
		ContractHash:   noTimeIn.ContractRef.Hash,
		RevisionCommit: noTimeIn.Revision.Commit,
		PathGlob:       noTimeIn.PathGlob,
		Baseline:       "none",
		Options:        "",
	})
	if noTimeReport.EvaluationKey != wantNoTimeKey {
		t.Fatalf("zero evaluationTime key = %q, want %q", noTimeReport.EvaluationKey, wantNoTimeKey)
	}
	if _, err := time.Parse(time.RFC3339Nano, noTimeReport.EvaluatedAt); err != nil {
		t.Fatalf("zero evaluationTime evaluatedAt = %q: %v", noTimeReport.EvaluatedAt, err)
	}

	baseContract := mustContract(t, evalKeyParityContractJSON)
	baseRef := &client.ContractRef{Name: baseContract.Name, Version: 1, Hash: strings.Repeat("b", 64)}
	baseRev := &BaselineRevision{
		Revision: client.DatasetRevisionRef{
			Repo: "orders", Ref: "c000000000000000", Kind: "commit",
			Commit: "c000000000000000", Branch: "master",
		},
		CommitTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	baselineCases := []struct {
		name      string
		mutate    func(*Input)
		identity  string
		baselineK string
	}{
		{
			name:      "revision-only",
			mutate:    func(in *Input) { in.BaselineRevision = baseRev },
			identity:  "revision:orders@c000000000000000",
			baselineK: "revision",
		},
		{
			name: "contract-only",
			mutate: func(in *Input) {
				in.BaselineContract = baseContract
				in.BaselineContractRef = baseRef
				in.BaselineContractExplicit = true
			},
			identity:  "none|contract:" + baseRef.Name + "@1:" + baseRef.Hash,
			baselineK: "contract",
		},
		{
			name: "revision-and-contract",
			mutate: func(in *Input) {
				in.BaselineRevision = baseRev
				in.BaselineContract = baseContract
				in.BaselineContractRef = baseRef
				in.BaselineContractExplicit = true
			},
			identity:  "revision:orders@c000000000000000|contract:" + baseRef.Name + "@1:" + baseRef.Hash,
			baselineK: "revision",
		},
	}
	for _, tc := range baselineCases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseIn
			tc.mutate(&in)
			report := Evaluate(in)
			wantKey := evalParityIndependentKey(KeyInput{
				ContractHash:   in.ContractRef.Hash,
				RevisionCommit: in.Revision.Commit,
				PathGlob:       in.PathGlob,
				Baseline:       tc.identity,
				Options:        "evaluationTime=" + at.UTC().Format(time.RFC3339Nano),
			})
			if report.EvaluationKey != wantKey {
				t.Fatalf("evaluationKey = %q, want %q", report.EvaluationKey, wantKey)
			}
			if report.Baseline == nil || report.Baseline.Kind != tc.baselineK {
				t.Fatalf("baseline = %+v, want kind %q", report.Baseline, tc.baselineK)
			}
			if report.EvaluationKey == baseReport.EvaluationKey {
				t.Fatalf("baseline identity did not change evaluationKey")
			}
		})
	}

	// Request identity changes when any key input changes; files do not.
	changedInputs := []struct {
		name   string
		mutate func(*Input)
	}{
		{"contract-hash", func(in *Input) { in.ContractRef.Hash = strings.Repeat("9", 64) }},
		{"revision-commit", func(in *Input) { in.Revision.Commit = "c222222222222222" }},
		{"path-glob", func(in *Input) { in.PathGlob = "/*.ndjson" }},
		{"evaluation-time", func(in *Input) { in.EvaluationTime = at.Add(time.Second) }},
		{"baseline", func(in *Input) { in.BaselineRevision = baseRev }},
	}
	for _, tc := range changedInputs {
		t.Run("changed-"+tc.name, func(t *testing.T) {
			in := baseIn
			tc.mutate(&in)
			if got := Evaluate(in).EvaluationKey; got == baseReport.EvaluationKey {
				t.Fatalf("%s change did not change evaluationKey %q", tc.name, got)
			}
		})
	}
	fileChangedIn := baseIn
	fileChangedIn.Files = []FileSource{
		fileSource("z.jsonl", "{\"id\":9}\n"),
		fileSource("a.jsonl", "{\"id\":8}\n"),
	}
	if got := Evaluate(fileChangedIn).EvaluationKey; got != baseReport.EvaluationKey {
		t.Fatalf("file content/list changed evaluationKey: %q vs %q", got, baseReport.EvaluationKey)
	}

	// Nil contract unavailable report omits evaluationKey entirely.
	nilReport := Evaluate(unavailableParityInput())
	if nilReport.EvaluationKey != "" {
		t.Fatalf("nil-contract evaluationKey = %q", nilReport.EvaluationKey)
	}
	nilRaw, err := json.Marshal(nilReport)
	if err != nil {
		t.Fatal(err)
	}
	nilObj := evalParityDecodeObject(t, "unavailable-nil-contract", nilRaw)
	if _, ok := nilObj["evaluationKey"]; ok {
		t.Fatalf("nil-contract unavailable report serialized evaluationKey: %s", nilRaw)
	}
}

// ---- determinism and ordering ----

func evalParityReverseInput(in Input) Input {
	out := in
	if len(in.Files) > 0 {
		out.Files = append([]FileSource(nil), in.Files...)
		for i, j := 0, len(out.Files)-1; i < j; i, j = i+1, j-1 {
			out.Files[i], out.Files[j] = out.Files[j], out.Files[i]
		}
	}
	if in.BaselineRevision != nil {
		base := *in.BaselineRevision
		if len(base.Files) > 0 {
			base.Files = append([]FileSource(nil), base.Files...)
			for i, j := 0, len(base.Files)-1; i < j; i, j = i+1, j-1 {
				base.Files[i], base.Files[j] = base.Files[j], base.Files[i]
			}
		}
		out.BaselineRevision = &base
	}
	return out
}

func TestEvaluateParityReportDeterminism(t *testing.T) {
	cases := evalParityCases(t)
	cases = append(cases, evalParityCase{
		Name:  "unavailable-nil-contract",
		Input: unavailableParityInput(),
	})
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			first := Evaluate(tc.Input)
			firstRaw, err := json.Marshal(first)
			if err != nil {
				t.Fatalf("marshal first report: %v", err)
			}
			if tc.Name != "unavailable-nil-contract" && !evalParityHashRE.MatchString(first.EvaluationKey) {
				t.Fatalf("evaluationKey = %q", first.EvaluationKey)
			}
			for i := range 16 {
				again := Evaluate(tc.Input)
				if again.EvaluationKey != first.EvaluationKey || again.EvaluatedAt != first.EvaluatedAt {
					t.Fatalf("run %d identity changed: key %q/%q evaluatedAt %q/%q",
						i, first.EvaluationKey, again.EvaluationKey, first.EvaluatedAt, again.EvaluatedAt)
				}
				againRaw, err := json.Marshal(again)
				if err != nil {
					t.Fatalf("marshal run %d: %v", i, err)
				}
				if !bytes.Equal(firstRaw, againRaw) {
					t.Fatalf("run %d report drifted:\n first: %s\n again: %s", i, firstRaw, againRaw)
				}
			}
			// Selected and baseline file lists are sorted by path, so reversing
			// the caller's FileSource order must not alter the report bytes.
			reversedRaw, err := json.Marshal(Evaluate(evalParityReverseInput(tc.Input)))
			if err != nil {
				t.Fatalf("marshal reversed report: %v", err)
			}
			if !bytes.Equal(firstRaw, reversedRaw) {
				t.Fatalf("reversing file input changed report:\n first: %s\n reversed: %s", firstRaw, reversedRaw)
			}
		})
	}

	t.Run("baseline-file-order", func(t *testing.T) {
		doc := mustContract(t, driftParityContract)
		baseA := fileSource("base-a.jsonl", strings.Join([]string{
			`{"id":1,"category":"A","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":2,"category":"A","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":3,"category":"B","amount":10,"legacy":"x","note":"alpha"}`,
		}, "\n")+"\n")
		baseB := fileSource("base-b.jsonl", strings.Join([]string{
			`{"id":4,"category":"B","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":5,"category":"C","amount":10,"legacy":"x","note":"alpha"}`,
			`{"id":6,"category":"C","amount":10,"legacy":"x","note":"alpha"}`,
		}, "\n")+"\n")
		rev := client.DatasetRevisionRef{
			Repo: "parity", Ref: "c000000000000000", Kind: "commit",
			Commit: "c000000000000000", Branch: "master",
		}
		inA := driftParityInput(doc, driftParityFiles()...)
		inA.BaselineRevision = &BaselineRevision{Revision: rev, Files: []FileSource{baseB, baseA}}
		inB := inA
		inB.BaselineRevision = &BaselineRevision{Revision: rev, Files: []FileSource{baseA, baseB}}
		rawA, err := json.Marshal(Evaluate(inA))
		if err != nil {
			t.Fatal(err)
		}
		rawB, err := json.Marshal(Evaluate(inB))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(rawA, rawB) {
			t.Fatalf("baseline file order changed report:\n A: %s\n B: %s", rawA, rawB)
		}
	})
}
