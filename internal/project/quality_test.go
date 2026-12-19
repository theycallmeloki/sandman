package project

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func withQuality(t *testing.T, block string) string {
	t.Helper()
	return replaceOnce(t, baseProject, "    input: in\n", "    input: in\n"+strings.TrimPrefix(block, "\n"))
}

func TestQualityValidParsed(t *testing.T) {
	yamlText := withQuality(t, `
    quality:
      minFiles: 2
      minDatums: 3
      maxFailureRatio: 0.05
      requiredPaths:
        - "model.bin"
        - "metrics/*.json"
        - "parts/file-[0-9].parquet"
      checks:
        - name: non-empty
          builtin: nonempty
        - name: schema-check
          builtin: schema
          schemaPath: "schema/metrics.json"
          pattern: "metrics/*.json"
        - name: extensions-check
          builtin: expectedExtensions
          extensions: [".json", ".parquet"]
        - name: no-shrink
          builtin: maxSizeReduction
          maxReductionRatio: 0.7
        - name: prior-output
          builtin: previousOutput
          minRetainedRatio: 0.9
        - name: custom-validate
          command: ["python", "validate.py", "--strict"]
          timeout: 2m
          expectedExitCode: 0
          artifact: "quality/report.json"
      quarantine:
        enabled: true
        onFailure: quarantine
        repository: quarantine
        branch: quarantine/out
        pathPrefix: ".quarantine"
`)
	yamlText = replaceOnce(t, yamlText, "  - name: src\n", "  - name: src\n  - name: quarantine\n")

	proj, rep := Parse("sandman.yaml", []byte(yamlText))
	if !rep.Valid {
		t.Fatalf("valid quality project rejected: %+v", rep.Diagnostics)
	}
	if len(proj.Pipelines) != 1 || proj.Pipelines[0].Quality == nil {
		t.Fatalf("quality block not decoded: %+v", proj.Pipelines)
	}
	q := proj.Pipelines[0].Quality
	if q.MinFiles == nil || *q.MinFiles != 2 {
		t.Fatalf("minFiles = %v, want 2", q.MinFiles)
	}
	if q.MinDatums == nil || *q.MinDatums != 3 {
		t.Fatalf("minDatums = %v, want 3", q.MinDatums)
	}
	if q.MaxFailureRatio == nil || *q.MaxFailureRatio != 0.05 {
		t.Fatalf("maxFailureRatio = %v, want 0.05", q.MaxFailureRatio)
	}
	wantPaths := []string{"model.bin", "metrics/*.json", "parts/file-[0-9].parquet"}
	if !reflect.DeepEqual(q.RequiredPaths, wantPaths) {
		t.Fatalf("requiredPaths = %v, want %v", q.RequiredPaths, wantPaths)
	}
	if len(q.Checks) != 6 {
		t.Fatalf("checks = %d, want 6: %+v", len(q.Checks), q.Checks)
	}
	custom := q.Checks[5]
	if custom.Name != "custom-validate" || custom.Builtin != "" || !reflect.DeepEqual(custom.Command, []string{"python", "validate.py", "--strict"}) ||
		custom.Timeout != "2m" || custom.ExpectedExitCode == nil || *custom.ExpectedExitCode != 0 || custom.Artifact != "quality/report.json" {
		t.Fatalf("custom check not decoded: %+v", custom)
	}
	if q.Quarantine == nil || q.Quarantine.Enabled == nil || !*q.Quarantine.Enabled ||
		q.Quarantine.OnFailure != "quarantine" || q.Quarantine.Repository != "quarantine" ||
		q.Quarantine.Branch != "quarantine/out" || q.Quarantine.PathPrefix != ".quarantine" {
		t.Fatalf("quarantine not decoded: %+v", q.Quarantine)
	}
	if _, err := proj.ClientPipelines(); err != nil {
		t.Fatalf("ClientPipelines rejected valid quality project: %v", err)
	}
}

func TestQualityValidVariants(t *testing.T) {
	cases := []struct {
		name  string
		block string
	}{
		{
			name: "quarantine defaults only",
			block: `
    quality:
      quarantine: {}
`,
		},
		{
			name: "all builtin check kinds without shorthand",
			block: `
    quality:
      checks:
        - name: non-empty
          builtin: nonempty
        - name: files
          builtin: minFiles
        - name: datums
          builtin: minDatums
        - name: failure-ratio
          builtin: maxFailureRatio
          maxFailureRatio: 0.25
        - name: required
          builtin: requiredPaths
          paths: ["model.bin"]
        - name: extensions
          builtin: expectedExtensions
          extensions: [".json"]
        - name: schema-check
          builtin: schema
          schemaPath: "schema.json"
        - name: shrink
          builtin: maxSizeReduction
        - name: previous
          builtin: previousOutput
`,
		},
		{
			name: "custom command defaults",
			block: `
    quality:
      checks:
        - name: custom
          command: ["true"]
`,
		},
		{
			name: "fail policy without repository",
			block: `
    quality:
      minFiles: 0
      minDatums: 0
      maxFailureRatio: 0
      quarantine:
        enabled: false
        onFailure: fail
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rep := Parse("sandman.yaml", []byte(withQuality(t, tc.block)))
			if !rep.Valid {
				t.Fatalf("valid quality block rejected: %+v", rep.Diagnostics)
			}
		})
	}
}

func TestQualityOmittedIsBackwardCompatible(t *testing.T) {
	proj, rep := Parse("sandman.yaml", []byte(baseProject))
	if !rep.Valid {
		t.Fatalf("project without quality block rejected: %+v", rep.Diagnostics)
	}
	if proj.Pipelines[0].Quality != nil {
		t.Fatalf("omitted quality block decoded non-nil: %+v", proj.Pipelines[0].Quality)
	}
}

func TestQualityPartialOutputPolicyConfigAndDefaults(t *testing.T) {
	for _, tc := range []struct {
		name     string
		block    string
		want     string
		explicit bool
	}{
		{name: "default conservative retain", block: "    quality:\n      maxFailureRatio: 0.5\n", want: QualityPartialOutputRetain},
		{name: "explicit publish", block: "    quality:\n      maxFailureRatio: 0.5\n      partialOutput:\n        onFailure: publish\n", want: QualityPartialOutputPublish, explicit: true},
		{name: "explicit retain", block: "    quality:\n      maxFailureRatio: 0.5\n      partialOutput:\n        onFailure: retain\n", want: QualityPartialOutputRetain, explicit: true},
		{name: "explicit quarantine", block: "    quality:\n      maxFailureRatio: 0.5\n      partialOutput:\n        onFailure: quarantine\n", want: QualityPartialOutputQuarantine, explicit: true},
		{name: "empty partial block defaults retain", block: "    quality:\n      maxFailureRatio: 0.5\n      partialOutput: {}\n", want: QualityPartialOutputRetain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proj, rep := Parse("sandman.yaml", []byte(withQuality(t, tc.block)))
			if !rep.Valid {
				t.Fatalf("valid partialOutput block rejected: %+v", rep.Diagnostics)
			}
			q := proj.Pipelines[0].Quality
			if q == nil {
				t.Fatal("quality block not decoded")
			}
			if got := ResolvePartialOutputPolicy(q); got != tc.want {
				t.Fatalf("ResolvePartialOutputPolicy = %q, want %q", got, tc.want)
			}
			if tc.explicit && (q.PartialOutput == nil || q.PartialOutput.OnFailure != tc.want) {
				t.Fatalf("partialOutput not decoded: %+v", q.PartialOutput)
			}
		})
	}
	if got := ResolvePartialOutputPolicy(nil); got != "" {
		t.Fatalf("ResolvePartialOutputPolicy(nil) = %q, want empty (no quality gate)", got)
	}
	_, rep := Parse("sandman.yaml", []byte(withQuality(t, "    quality:\n      maxFailureRatio: 0.5\n      partialOutput:\n        onFailure: bogus\n")))
	if rep.Valid {
		t.Fatal("invalid partialOutput policy accepted")
	}
	found := false
	for _, d := range rep.Diagnostics {
		if d.Code == "invalid_quality" && d.Path == "pipelines[0].quality.partialOutput.onFailure" {
			found = true
		}
	}
	if !found {
		t.Fatalf("invalid partialOutput diagnostics = %+v", rep.Diagnostics)
	}
}

func TestQualityInvalidDiagnostics(t *testing.T) {
	cases := []struct {
		name    string
		block   string
		code    string
		path    string
		wantMsg string
	}{
		{
			name:    "empty quality block",
			block:   "    quality: {}\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality",
			wantMsg: "must declare at least one expectation",
		},
		{
			name:    "unknown quality field",
			block:   "    quality:\n      minFile: 1\n",
			code:    "unknown_field",
			path:    "pipelines[0].quality.minFile",
			wantMsg: `unknown field "minFile"`,
		},
		{
			name:    "quality with only empty list",
			block:   "    quality:\n      requiredPaths: []\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality",
			wantMsg: "must declare at least one expectation",
		},
		{
			name:    "wrong type minFiles",
			block:   "    quality:\n      minFiles: \"two\"\n",
			code:    "invalid_type",
			path:    "pipelines[0].quality.minFiles",
			wantMsg: "expected an integer",
		},
		{
			name:    "wrong type maxFailureRatio",
			block:   "    quality:\n      maxFailureRatio: \"half\"\n",
			code:    "invalid_type",
			path:    "pipelines[0].quality.maxFailureRatio",
			wantMsg: "expected a number",
		},
		{
			name:    "negative minFiles",
			block:   "    quality:\n      minFiles: -1\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.minFiles",
			wantMsg: "between 0 and 1000000",
		},
		{
			name:    "minFiles over limit",
			block:   "    quality:\n      minFiles: 1000001\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.minFiles",
			wantMsg: "between 0 and 1000000",
		},
		{
			name:    "negative minDatums",
			block:   "    quality:\n      minDatums: -2\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.minDatums",
			wantMsg: "between 0 and 1000000",
		},
		{
			name:    "minDatums over limit",
			block:   "    quality:\n      minDatums: 1000001\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.minDatums",
			wantMsg: "between 0 and 1000000",
		},
		{
			name:    "maxFailureRatio below zero",
			block:   "    quality:\n      maxFailureRatio: -0.1\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.maxFailureRatio",
			wantMsg: "between 0 and 1",
		},
		{
			name:    "maxFailureRatio above one",
			block:   "    quality:\n      maxFailureRatio: 1.5\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.maxFailureRatio",
			wantMsg: "between 0 and 1",
		},
		{
			name:    "maxFailureRatio NaN",
			block:   "    quality:\n      maxFailureRatio: .nan\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.maxFailureRatio",
			wantMsg: "finite number between 0 and 1",
		},
		{
			name:    "requiredPaths URL scheme",
			block:   "    quality:\n      requiredPaths: [\"s3://bucket/model.bin\"]\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.requiredPaths[0]",
			wantMsg: "URL scheme",
		},
		{
			name:    "requiredPaths absolute",
			block:   "    quality:\n      requiredPaths: [\"/etc/passwd\"]\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.requiredPaths[0]",
			wantMsg: "not an absolute path",
		},
		{
			name:    "requiredPaths traversal",
			block:   "    quality:\n      requiredPaths: [\"../model.bin\"]\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.requiredPaths[0]",
			wantMsg: "path components",
		},
		{
			name:    "requiredPaths backslash",
			block:   "    quality:\n      requiredPaths: [\"model\\\\bin\"]\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.requiredPaths[0]",
			wantMsg: "forward slashes",
		},
		{
			name:    "requiredPaths invalid glob",
			block:   "    quality:\n      requiredPaths: [\"metrics/[\"]\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.requiredPaths[0]",
			wantMsg: "invalid glob pattern",
		},
		{
			name:    "requiredPaths control character",
			block:   "    quality:\n      requiredPaths: [\"bad\\npath\"]\n",
			code:    "invalid_quality",
			path:    "pipelines[0].quality.requiredPaths[0]",
			wantMsg: "control characters",
		},
		{
			name:    "duplicate requiredPaths",
			block:   "    quality:\n      requiredPaths: [\"model.bin\", \"model.bin\"]\n",
			code:    "duplicate_name",
			path:    "pipelines[0].quality.requiredPaths[1]",
			wantMsg: "duplicate requiredPaths path",
		},
		{
			name: "check missing name",
			block: `
    quality:
      checks:
        - builtin: nonempty
`,
			code:    "missing_required",
			path:    "pipelines[0].quality.checks[0].name",
			wantMsg: "must declare a name",
		},
		{
			name: "check invalid name",
			block: `
    quality:
      checks:
        - name: "bad name"
          builtin: nonempty
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].name",
			wantMsg: "invalid check name",
		},
		{
			name: "check name conflicts with builtin name",
			block: `
    quality:
      checks:
        - name: minFiles
          command: ["true"]
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].name",
			wantMsg: "conflicts with a built-in quality check name",
		},
		{
			name: "duplicate check names",
			block: `
    quality:
      checks:
        - name: same
          command: ["true"]
        - name: same
          command: ["false"]
`,
			code:    "duplicate_name",
			path:    "pipelines[0].quality.checks[1].name",
			wantMsg: `duplicate quality check name "same"`,
		},
		{
			name: "conflicting builtin and command",
			block: `
    quality:
      checks:
        - name: both
          builtin: nonempty
          command: ["true"]
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0]",
			wantMsg: "cannot set both builtin and command",
		},
		{
			name: "check without builtin or command",
			block: `
    quality:
      checks:
        - name: neither
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0]",
			wantMsg: "must set either builtin",
		},
		{
			name: "unknown builtin",
			block: `
    quality:
      checks:
        - name: magic
          builtin: magic
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].builtin",
			wantMsg: `unknown builtin check "magic"`,
		},
		{
			name: "builtin conflicts with shorthand",
			block: `
    quality:
      minFiles: 1
      checks:
        - name: files
          builtin: minFiles
          minFiles: 2
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].builtin",
			wantMsg: "conflicts with",
		},
		{
			name: "duplicate builtin checks",
			block: `
    quality:
      checks:
        - name: first
          builtin: nonempty
        - name: second
          builtin: nonempty
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[1].builtin",
			wantMsg: "configure each built-in expectation once",
		},
		{
			name: "builtin only field on command check",
			block: `
    quality:
      checks:
        - name: custom
          command: ["true"]
          minFiles: 2
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].minFiles",
			wantMsg: "only valid for a builtin check",
		},
		{
			name: "command field on builtin check",
			block: `
    quality:
      checks:
        - name: check
          builtin: nonempty
          timeout: 10s
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].timeout",
			wantMsg: "only valid for a custom command check",
		},
		{
			name: "field not valid for builtin",
			block: `
    quality:
      checks:
        - name: check
          builtin: nonempty
          paths: ["a"]
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].paths",
			wantMsg: `not valid for builtin "nonempty"`,
		},
		{
			name: "builtin requiredPaths missing paths",
			block: `
    quality:
      checks:
        - name: required
          builtin: requiredPaths
`,
			code:    "missing_required",
			path:    "pipelines[0].quality.checks[0].paths",
			wantMsg: "at least one path",
		},
		{
			name: "builtin requiredPaths bad path",
			block: `
    quality:
      checks:
        - name: required
          builtin: requiredPaths
          paths: ["../secret"]
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].paths[0]",
			wantMsg: "path components",
		},
		{
			name: "builtin expectedExtensions missing",
			block: `
    quality:
      checks:
        - name: ext
          builtin: expectedExtensions
`,
			code:    "missing_required",
			path:    "pipelines[0].quality.checks[0].extensions",
			wantMsg: "at least one extension",
		},
		{
			name: "builtin expectedExtensions invalid",
			block: `
    quality:
      checks:
        - name: ext
          builtin: expectedExtensions
          extensions: ["json"]
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].extensions[0]",
			wantMsg: "dot-prefixed extension",
		},
		{
			name: "builtin expectedExtensions duplicate",
			block: `
    quality:
      checks:
        - name: ext
          builtin: expectedExtensions
          extensions: [".JSON", ".json"]
`,
			code:    "duplicate_name",
			path:    "pipelines[0].quality.checks[0].extensions[1]",
			wantMsg: "duplicate extension",
		},
		{
			name: "builtin schema missing schemaPath",
			block: `
    quality:
      checks:
        - name: schema
          builtin: schema
`,
			code:    "missing_required",
			path:    "pipelines[0].quality.checks[0].schemaPath",
			wantMsg: "must declare schemaPath",
		},
		{
			name: "builtin schema scheme schemaPath",
			block: `
    quality:
      checks:
        - name: schema
          builtin: schema
          schemaPath: "file:///tmp/schema.json"
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].schemaPath",
			wantMsg: "URL scheme",
		},
		{
			name: "builtin schema invalid pattern",
			block: `
    quality:
      checks:
        - name: schema
          builtin: schema
          schemaPath: "schema.json"
          pattern: "metrics/["
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].pattern",
			wantMsg: "invalid glob pattern",
		},
		{
			name: "builtin maxSizeReduction ratio out of range",
			block: `
    quality:
      checks:
        - name: shrink
          builtin: maxSizeReduction
          maxReductionRatio: 1.2
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].maxReductionRatio",
			wantMsg: "between 0 and 1",
		},
		{
			name: "builtin previousOutput ratio out of range",
			block: `
    quality:
      checks:
        - name: previous
          builtin: previousOutput
          minRetainedRatio: -0.2
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].minRetainedRatio",
			wantMsg: "between 0 and 1",
		},
		{
			name: "builtin minFiles zero",
			block: `
    quality:
      checks:
        - name: files
          builtin: minFiles
          minFiles: 0
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].minFiles",
			wantMsg: "between 1",
		},
		{
			name: "command empty list",
			block: `
    quality:
      checks:
        - name: custom
          command: []
`,
			code:    "missing_required",
			path:    "pipelines[0].quality.checks[0].command",
			wantMsg: "must not be empty",
		},
		{
			name: "command empty executable",
			block: `
    quality:
      checks:
        - name: custom
          command: ["  "]
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].command[0]",
			wantMsg: "executable must not be empty",
		},
		{
			name: "command control character",
			block: `
    quality:
      checks:
        - name: custom
          command: ["echo", "bad\narg"]
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].command[1]",
			wantMsg: "must not contain NUL or newline",
		},
		{
			name: "command timeout invalid",
			block: `
    quality:
      checks:
        - name: custom
          command: ["true"]
          timeout: 0s
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].timeout",
			wantMsg: "positive duration",
		},
		{
			name: "command timeout too long",
			block: `
    quality:
      checks:
        - name: custom
          command: ["true"]
          timeout: 25h
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].timeout",
			wantMsg: "positive duration",
		},
		{
			name: "command expectedExitCode out of range",
			block: `
    quality:
      checks:
        - name: custom
          command: ["true"]
          expectedExitCode: 256
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].expectedExitCode",
			wantMsg: "between 0 and 255",
		},
		{
			name: "command artifact absolute",
			block: `
    quality:
      checks:
        - name: custom
          command: ["true"]
          artifact: "/tmp/report.json"
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].artifact",
			wantMsg: "not an absolute path",
		},
		{
			name: "command artifact glob",
			block: `
    quality:
      checks:
        - name: custom
          command: ["true"]
          artifact: "quality/*.json"
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.checks[0].artifact",
			wantMsg: "literal path",
		},
		{
			name: "quarantine unsupported onFailure",
			block: `
    quality:
      quarantine:
        onFailure: delete
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.quarantine.onFailure",
			wantMsg: "unsupported",
		},
		{
			name: "quarantine invalid repository name",
			block: `
    quality:
      quarantine:
        repository: "../bad"
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.quarantine.repository",
			wantMsg: "invalid quarantine repository name",
		},
		{
			name: "quarantine undeclared repository",
			block: `
    quality:
      quarantine:
        repository: missing
`,
			code:    "missing_reference",
			path:    "pipelines[0].quality.quarantine.repository",
			wantMsg: `not declared under repos`,
		},
		{
			name: "quarantine pipeline output repository",
			block: `
    quality:
      quarantine:
        repository: run
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.quarantine.repository",
			wantMsg: "own output repository",
		},
		{
			name: "quarantine invalid branch",
			block: `
    quality:
      quarantine:
        branch: "bad branch"
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.quarantine.branch",
			wantMsg: "branch name",
		},
		{
			name: "quarantine pathPrefix glob",
			block: `
    quality:
      quarantine:
        pathPrefix: "failures/*"
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.quarantine.pathPrefix",
			wantMsg: "literal path",
		},
		{
			name: "quarantine pathPrefix scheme",
			block: `
    quality:
      quarantine:
        pathPrefix: "file:///quarantine"
`,
			code:    "invalid_quality",
			path:    "pipelines[0].quality.quarantine.pathPrefix",
			wantMsg: "URL scheme",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := ValidateBytes("sandman.yaml", []byte(withQuality(t, tc.block)))
			if rep.Valid {
				t.Fatalf("expected invalid project, got valid: %+v", rep)
			}
			for _, d := range rep.Diagnostics {
				if d.Code == tc.code && d.Path == tc.path && strings.Contains(d.Message, tc.wantMsg) {
					return
				}
			}
			t.Fatalf("no %s diagnostic at %s containing %q; got %+v", tc.code, tc.path, tc.wantMsg, rep.Diagnostics)
		})
	}
}

func TestQualityCollectionLimits(t *testing.T) {
	var paths strings.Builder
	paths.WriteString("    quality:\n      requiredPaths:\n")
	for i := 0; i <= MaxQualityRequiredPaths; i++ {
		fmt.Fprintf(&paths, "        - \"file-%d.bin\"\n", i)
	}
	rep := ValidateBytes("sandman.yaml", []byte(withQuality(t, paths.String())))
	if rep.Valid {
		t.Fatal("expected requiredPaths limit violation")
	}
	found := false
	for _, d := range rep.Diagnostics {
		if d.Code == "invalid_quality" && d.Path == "pipelines[0].quality.requiredPaths" && strings.Contains(d.Message, "the limit is") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing requiredPaths limit diagnostic: %+v", rep.Diagnostics)
	}

	var checks strings.Builder
	checks.WriteString("    quality:\n      checks:\n")
	for i := 0; i <= MaxQualityChecks; i++ {
		fmt.Fprintf(&checks, "        - name: check-%d\n          command: [\"true\"]\n", i)
	}
	rep = ValidateBytes("sandman.yaml", []byte(withQuality(t, checks.String())))
	if rep.Valid {
		t.Fatal("expected checks limit violation")
	}
	found = false
	for _, d := range rep.Diagnostics {
		if d.Code == "invalid_quality" && d.Path == "pipelines[0].quality.checks" && strings.Contains(d.Message, "the limit is") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing checks limit diagnostic: %+v", rep.Diagnostics)
	}
}

func TestQualitySerializationRoundTrip(t *testing.T) {
	yamlText := withQuality(t, `
    quality:
      minFiles: 2
      minDatums: 3
      maxFailureRatio: 0.05
      requiredPaths: ["model.bin", "metrics/*.json"]
      checks:
        - name: schema-check
          builtin: schema
          schemaPath: "schema/metrics.json"
          pattern: "metrics/*.json"
        - name: custom-validate
          command: ["python", "validate.py"]
          timeout: 2m
          expectedExitCode: 1
          artifact: "quality/report.json"
      quarantine:
        enabled: true
        onFailure: fail
        repository: src
        branch: quarantine/out
        pathPrefix: ".quarantine"
`)
	proj, rep := Parse("sandman.yaml", []byte(yamlText))
	if !rep.Valid {
		t.Fatalf("fixture invalid: %+v", rep.Diagnostics)
	}
	want := proj.Pipelines[0].Quality

	out, err := yaml.Marshal(proj)
	if err != nil {
		t.Fatalf("yaml.Marshal: %v", err)
	}
	if !strings.Contains(string(out), "quality:") {
		t.Fatalf("marshaled project omitted quality block:\n%s", out)
	}
	round, rep := Parse("roundtrip.yaml", out)
	if !rep.Valid {
		t.Fatalf("round-tripped project invalid: %+v\n%s", rep.Diagnostics, out)
	}
	if !reflect.DeepEqual(round.Pipelines[0].Quality, want) {
		t.Fatalf("yaml round-trip mismatch:\n got %+v\nwant %+v", round.Pipelines[0].Quality, want)
	}

	jsonData, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var decoded Quality
	if err := json.Unmarshal(jsonData, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(&decoded, want) {
		t.Fatalf("json round-trip mismatch:\n got %+v\nwant %+v", &decoded, want)
	}

	var raw map[string]any
	if err := json.Unmarshal(jsonData, &raw); err != nil {
		t.Fatalf("json.Unmarshal map: %v", err)
	}
	for _, key := range []string{"minFiles", "minDatums", "maxFailureRatio", "requiredPaths", "checks", "quarantine"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("JSON serialization missing %q: %s", key, jsonData)
		}
	}

	plain, rep := Parse("sandman.yaml", []byte(baseProject))
	if !rep.Valid {
		t.Fatalf("base project invalid: %+v", rep.Diagnostics)
	}
	plainOut, err := yaml.Marshal(plain)
	if err != nil {
		t.Fatalf("yaml.Marshal plain: %v", err)
	}
	if strings.Contains(string(plainOut), "quality:") {
		t.Fatalf("project without quality serialized a quality block:\n%s", plainOut)
	}
}
