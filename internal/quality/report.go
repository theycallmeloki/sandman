package quality

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// SaveReport writes the structured quality report as a durable sidecar in
// jobDir (quality.json) using an atomic temp+rename write. The report is
// normalized (schemaVersion, checks array) before serialization.
func SaveReport(jobDir string, report Report) error {
	if jobDir == "" {
		return fmt.Errorf("quality: empty job directory")
	}
	report.Normalize()
	if report.SchemaVersion != SchemaVersion {
		return fmt.Errorf("quality: unsupported report schemaVersion %d", report.SchemaVersion)
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("quality: marshal report: %w", err)
	}
	b = append(b, '\n')
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return fmt.Errorf("quality: create job directory: %w", err)
	}
	tmp := filepath.Join(jobDir, ReportFileName+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("quality: write report: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(jobDir, ReportFileName)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("quality: commit report: %w", err)
	}
	return nil
}

// LoadReport reads a job's durable quality report from jobDir/quality.json.
// Missing reports return the os error wrapped with context; unsupported
// schema versions and corrupt reports are explicit errors.
func LoadReport(jobDir string) (Report, error) {
	if jobDir == "" {
		return Report{}, fmt.Errorf("quality: empty job directory")
	}
	b, err := os.ReadFile(filepath.Join(jobDir, ReportFileName))
	if err != nil {
		return Report{}, fmt.Errorf("quality: read report: %w", err)
	}
	var report Report
	if err := json.Unmarshal(b, &report); err != nil {
		return Report{}, fmt.Errorf("quality: decode report: %w", err)
	}
	if report.SchemaVersion != SchemaVersion {
		return Report{}, fmt.Errorf("quality: unsupported report schemaVersion %d", report.SchemaVersion)
	}
	report.Normalize()
	return report, nil
}

// ReportPath returns the durable quality report path for a job directory.
func ReportPath(jobDir string) string {
	return filepath.Join(jobDir, ReportFileName)
}
