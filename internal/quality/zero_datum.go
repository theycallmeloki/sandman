package quality

// Zero-datum job outcomes.
//
// A job whose resolved inputs enumerate no datums never opens an output
// commit. Historically that always settled as success with no output. A
// pipeline that declares a quality contract (minDatums/minFiles/requiredPaths
// and checks) must have that contract evaluated before success settlement,
// and the job record/evidence must distinguish *why* there were zero datums:
//
//   - violating: a declared quality contract rejected the empty result (or
//     its evaluation failed closed);
//   - unresolved_pairing: a multi-input job has an input side bound without a
//     finished commit at job creation (its pairing side is unresolved);
//   - configured_empty: the pipeline declares a quality contract that accepts
//     the empty result (its configuration explicitly allows the empty case);
//   - legitimate_empty: inputs resolved completely and produced no datums,
//     and the pipeline declares no quality contract.
//
// The outcome is persisted in <jobDir>/zero_datum.json so zero-datum behavior
// is observable evidence, never a silent shortcut.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ZeroDatumOutcomeSchemaVersion is the only persisted zero-datum outcome
// schema version accepted.
const ZeroDatumOutcomeSchemaVersion = 1

// ZeroDatumOutcomeFileName is the durable sidecar file written in a job
// directory.
const ZeroDatumOutcomeFileName = "zero_datum.json"

// MaxReasonLength bounds human/JSON quality failure reasons including the
// appended zero-datum classification.
const MaxReasonLength = 4000

// ZeroDatumCategory classifies one zero-datum job outcome.
type ZeroDatumCategory string

const (
	ZeroDatumCategoryViolating         ZeroDatumCategory = "violating"
	ZeroDatumCategoryUnresolvedPairing ZeroDatumCategory = "unresolved_pairing"
	ZeroDatumCategoryConfiguredEmpty   ZeroDatumCategory = "configured_empty"
	ZeroDatumCategoryLegitimateEmpty   ZeroDatumCategory = "legitimate_empty"
)

// ZeroDatumOutcome is the structured classification of one zero-datum job.
// QualityPassed is present only when a quality contract was declared and
// evaluated; UnresolvedSides names the multi-input bindings with no finished
// commit at job creation.
type ZeroDatumOutcome struct {
	SchemaVersion   int               `json:"schemaVersion"`
	JobID           string            `json:"jobId,omitempty"`
	Pipeline        string            `json:"pipeline,omitempty"`
	Category        ZeroDatumCategory `json:"category"`
	Reason          string            `json:"reason"`
	UnresolvedSides []string          `json:"unresolvedSides,omitempty"`
	QualityDeclared bool              `json:"qualityDeclared"`
	QualityPassed   *bool             `json:"qualityPassed,omitempty"`
}

// Description renders the outcome for job/quality reason evidence.
func (o ZeroDatumOutcome) Description() string {
	if o.Reason == "" {
		return "zero-datum outcome: " + string(o.Category)
	}
	return "zero-datum outcome: " + string(o.Category) + ": " + o.Reason
}

// ZeroDatumBinding is the neutral per-input-binding view used to detect
// unresolved pairing sides. Label is the input side's display label and
// Commit is the frozen commit ID (empty when no finished head existed).
type ZeroDatumBinding struct {
	Label  string
	Commit string
}

// UnresolvedPairingSides returns the labels of input bindings with no frozen
// commit for a multi-input job. A binding without a commit means that side had
// no finished head when the job was created; the job's request keeps it
// explicitly empty (never late-bound), so the zero-datum result may reflect an
// unresolved pairing rather than genuinely empty data.
func UnresolvedPairingSides(bindings []ZeroDatumBinding) []string {
	if len(bindings) < 2 {
		return nil
	}
	var sides []string
	for _, b := range bindings {
		if b.Commit != "" {
			continue
		}
		label := b.Label
		if label == "" {
			label = "input"
		}
		sides = append(sides, label)
	}
	return sides
}

// ZeroDatumInput is the neutral evidence used to classify one zero-datum job.
type ZeroDatumInput struct {
	JobID           string
	Pipeline        string
	UnresolvedSides []string
	QualityDeclared bool
	Report          Report
	QualityErr      error
}

// ClassifyZeroDatum classifies a zero-datum job from its immutable unresolved
// input sides and the quality evaluation result (if the pipeline declared a
// quality block). Categories are mutually exclusive, in priority order:
// violating (failed/erroring declared contract), unresolved_pairing (an empty
// side in a multi-input pairing), configured_empty (declared contract passed),
// legitimate_empty (no declared contract; inputs resolved to no datums).
func ClassifyZeroDatum(in ZeroDatumInput) ZeroDatumOutcome {
	out := ZeroDatumOutcome{
		SchemaVersion:   ZeroDatumOutcomeSchemaVersion,
		JobID:           in.JobID,
		Pipeline:        in.Pipeline,
		UnresolvedSides: in.UnresolvedSides,
		QualityDeclared: in.QualityDeclared,
	}
	if in.QualityDeclared {
		passed := in.QualityErr == nil && in.Report.Passed
		out.QualityPassed = &passed
	}
	if in.QualityErr != nil {
		out.Category = ZeroDatumCategoryViolating
		out.Reason = "quality evaluation failed: " + in.QualityErr.Error()
		if len(out.UnresolvedSides) > 0 {
			out.Reason += "; unresolved input side(s): " + strings.Join(out.UnresolvedSides, ", ")
		}
		return out
	}
	if in.QualityDeclared && !in.Report.Passed {
		out.Category = ZeroDatumCategoryViolating
		parts := make([]string, 0)
		for _, c := range in.Report.FailedChecks() {
			name := c.Name
			if name == "" {
				name = "quality"
			}
			if c.Reason != "" {
				name += " (" + c.Reason + ")"
			}
			parts = append(parts, name)
		}
		if len(parts) > 0 {
			out.Reason = "quality requirements rejected the empty result: " + strings.Join(parts, "; ")
		} else {
			out.Reason = "quality requirements rejected the empty result"
		}
		if len(out.UnresolvedSides) > 0 {
			out.Reason += "; unresolved input side(s): " + strings.Join(out.UnresolvedSides, ", ")
		}
		return out
	}
	if len(out.UnresolvedSides) > 0 {
		out.Category = ZeroDatumCategoryUnresolvedPairing
		out.Reason = "multi-input pairing has unresolved side(s): " + strings.Join(out.UnresolvedSides, ", ")
		return out
	}
	if in.QualityDeclared {
		out.Category = ZeroDatumCategoryConfiguredEmpty
		out.Reason = "declared quality contract accepts an empty dataset"
		return out
	}
	out.Category = ZeroDatumCategoryLegitimateEmpty
	out.Reason = "resolved inputs produced no datums"
	return out
}

// AnnotateZeroDatumQualityReason keeps the standard quality failure reason
// prefix/checks intact and appends the zero-datum classification.
func AnnotateZeroDatumQualityReason(reason string, outcome ZeroDatumOutcome) string {
	suffix := outcome.Description()
	if strings.Contains(reason, "zero-datum outcome:") {
		return reason
	}
	if strings.TrimSpace(reason) == "" {
		return suffix
	}
	combined := reason + "; " + suffix
	if len(combined) > MaxReasonLength {
		combined = combined[:MaxReasonLength]
	}
	return combined
}

// SaveZeroDatumOutcome atomically persists a job's zero-datum outcome next to
// its job/quality evidence.
func SaveZeroDatumOutcome(jobDir string, outcome ZeroDatumOutcome) error {
	if jobDir == "" {
		return fmt.Errorf("zero-datum outcome: empty job directory")
	}
	outcome.SchemaVersion = ZeroDatumOutcomeSchemaVersion
	b, err := json.MarshalIndent(outcome, "", "  ")
	if err != nil {
		return fmt.Errorf("zero-datum outcome: marshal: %w", err)
	}
	b = append(b, '\n')
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return fmt.Errorf("zero-datum outcome: create job directory: %w", err)
	}
	tmp := filepath.Join(jobDir, ZeroDatumOutcomeFileName+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("zero-datum outcome: write: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(jobDir, ZeroDatumOutcomeFileName)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("zero-datum outcome: commit: %w", err)
	}
	return nil
}

// LoadZeroDatumOutcome reads a job's durable zero-datum outcome sidecar.
func LoadZeroDatumOutcome(jobDir string) (ZeroDatumOutcome, error) {
	if jobDir == "" {
		return ZeroDatumOutcome{}, fmt.Errorf("zero-datum outcome: empty job directory")
	}
	b, err := os.ReadFile(filepath.Join(jobDir, ZeroDatumOutcomeFileName))
	if err != nil {
		return ZeroDatumOutcome{}, fmt.Errorf("zero-datum outcome: read: %w", err)
	}
	var outcome ZeroDatumOutcome
	if err := json.Unmarshal(b, &outcome); err != nil {
		return ZeroDatumOutcome{}, fmt.Errorf("zero-datum outcome: decode: %w", err)
	}
	if outcome.SchemaVersion != ZeroDatumOutcomeSchemaVersion {
		return ZeroDatumOutcome{}, fmt.Errorf("zero-datum outcome: unsupported schemaVersion %d", outcome.SchemaVersion)
	}
	return outcome, nil
}
