package main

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

	"sandman/internal/quality"
)

const (
	zeroDatumOutcomeSchemaVersion = 1
	zeroDatumOutcomeFileName      = "zero_datum.json"
)

type zeroDatumCategory string

const (
	zeroDatumCategoryViolating         zeroDatumCategory = "violating"
	zeroDatumCategoryUnresolvedPairing zeroDatumCategory = "unresolved_pairing"
	zeroDatumCategoryConfiguredEmpty   zeroDatumCategory = "configured_empty"
	zeroDatumCategoryLegitimateEmpty   zeroDatumCategory = "legitimate_empty"
)

// zeroDatumOutcome is the structured classification of one zero-datum job.
// QualityPassed is present only when a quality contract was declared and
// evaluated; UnresolvedSides names the multi-input bindings with no finished
// commit at job creation.
type zeroDatumOutcome struct {
	SchemaVersion   int               `json:"schemaVersion"`
	JobID           string            `json:"jobId,omitempty"`
	Pipeline        string            `json:"pipeline,omitempty"`
	Category        zeroDatumCategory `json:"category"`
	Reason          string            `json:"reason"`
	UnresolvedSides []string          `json:"unresolvedSides,omitempty"`
	QualityDeclared bool              `json:"qualityDeclared"`
	QualityPassed   *bool             `json:"qualityPassed,omitempty"`
}

// Description renders the outcome for job/quality reason evidence.
func (o zeroDatumOutcome) Description() string {
	if o.Reason == "" {
		return "zero-datum outcome: " + string(o.Category)
	}
	return "zero-datum outcome: " + string(o.Category) + ": " + o.Reason
}

// unresolvedPairingSides returns the labels of input bindings with no frozen
// commit for a multi-input job. A binding without a commit means that side had
// no finished head when the job was created; the job's request keeps it
// explicitly empty (never late-bound), so the zero-datum result may reflect an
// unresolved pairing rather than genuinely empty data.
func unresolvedPairingSides(rec *jobRec, inputs *preparedJobInputs) []string {
	var bindings []inputBinding
	if inputs != nil && len(inputs.Bindings) > 0 {
		bindings = inputs.Bindings
	} else if rec != nil {
		bindings = rec.InputBindings
	}
	if len(bindings) < 2 {
		return nil
	}
	var sides []string
	for _, b := range bindings {
		if b.Commit != "" {
			continue
		}
		label := bindingLabel(b)
		if label == "" {
			label = "input"
		}
		sides = append(sides, label)
	}
	return sides
}

// classifyZeroDatumOutcome classifies a zero-datum job from its immutable
// input bindings and the quality evaluation result (if the pipeline declared
// a quality block). Categories are mutually exclusive, in priority order:
// violating (failed/erroring declared contract), unresolved_pairing (an empty
// side in a multi-input pairing), configured_empty (declared contract passed),
// legitimate_empty (no declared contract; inputs resolved to no datums).
func classifyZeroDatumOutcome(pl pipelineRec, rec *jobRec, inputs *preparedJobInputs, report quality.Report, qualityDeclared bool, qerr error) zeroDatumOutcome {
	out := zeroDatumOutcome{
		SchemaVersion:   zeroDatumOutcomeSchemaVersion,
		Pipeline:        pl.Pipeline.Name,
		UnresolvedSides: unresolvedPairingSides(rec, inputs),
		QualityDeclared: qualityDeclared,
	}
	if rec != nil {
		out.JobID = rec.ID
		if out.Pipeline == "" {
			out.Pipeline = rec.Pipeline
		}
	}
	if qualityDeclared {
		passed := qerr == nil && report.Passed
		out.QualityPassed = &passed
	}
	if qerr != nil {
		out.Category = zeroDatumCategoryViolating
		out.Reason = "quality evaluation failed: " + qerr.Error()
		if len(out.UnresolvedSides) > 0 {
			out.Reason += "; unresolved input side(s): " + strings.Join(out.UnresolvedSides, ", ")
		}
		return out
	}
	if qualityDeclared && !report.Passed {
		out.Category = zeroDatumCategoryViolating
		parts := make([]string, 0)
		for _, c := range report.FailedChecks() {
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
		out.Category = zeroDatumCategoryUnresolvedPairing
		out.Reason = "multi-input pairing has unresolved side(s): " + strings.Join(out.UnresolvedSides, ", ")
		return out
	}
	if qualityDeclared {
		out.Category = zeroDatumCategoryConfiguredEmpty
		out.Reason = "declared quality contract accepts an empty dataset"
		return out
	}
	out.Category = zeroDatumCategoryLegitimateEmpty
	out.Reason = "resolved inputs produced no datums"
	return out
}

// annotateZeroDatumQualityReason keeps the standard quality failure reason
// prefix/checks intact and appends the zero-datum classification.
func annotateZeroDatumQualityReason(reason string, outcome zeroDatumOutcome) string {
	suffix := outcome.Description()
	if strings.Contains(reason, "zero-datum outcome:") {
		return reason
	}
	if strings.TrimSpace(reason) == "" {
		return suffix
	}
	combined := reason + "; " + suffix
	if len(combined) > maxQualityReasonLength {
		combined = combined[:maxQualityReasonLength]
	}
	return combined
}

// saveZeroDatumOutcome atomically persists a job's zero-datum outcome next to
// its job/quality evidence.
func saveZeroDatumOutcome(jobDir string, outcome zeroDatumOutcome) error {
	if jobDir == "" {
		return fmt.Errorf("zero-datum outcome: empty job directory")
	}
	outcome.SchemaVersion = zeroDatumOutcomeSchemaVersion
	b, err := json.MarshalIndent(outcome, "", "  ")
	if err != nil {
		return fmt.Errorf("zero-datum outcome: marshal: %w", err)
	}
	b = append(b, '\n')
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return fmt.Errorf("zero-datum outcome: create job directory: %w", err)
	}
	tmp := filepath.Join(jobDir, zeroDatumOutcomeFileName+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("zero-datum outcome: write: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(jobDir, zeroDatumOutcomeFileName)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("zero-datum outcome: commit: %w", err)
	}
	return nil
}

// loadZeroDatumOutcome reads a job's durable zero-datum outcome sidecar.
func loadZeroDatumOutcome(jobDir string) (zeroDatumOutcome, error) {
	if jobDir == "" {
		return zeroDatumOutcome{}, fmt.Errorf("zero-datum outcome: empty job directory")
	}
	b, err := os.ReadFile(filepath.Join(jobDir, zeroDatumOutcomeFileName))
	if err != nil {
		return zeroDatumOutcome{}, fmt.Errorf("zero-datum outcome: read: %w", err)
	}
	var outcome zeroDatumOutcome
	if err := json.Unmarshal(b, &outcome); err != nil {
		return zeroDatumOutcome{}, fmt.Errorf("zero-datum outcome: decode: %w", err)
	}
	if outcome.SchemaVersion != zeroDatumOutcomeSchemaVersion {
		return zeroDatumOutcome{}, fmt.Errorf("zero-datum outcome: unsupported schemaVersion %d", outcome.SchemaVersion)
	}
	return outcome, nil
}
