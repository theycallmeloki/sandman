package quality

import (
	"fmt"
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
	if err := writeReportFile(ReportPath(jobDir), report); err != nil {
		return err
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
	return readReportFile(ReportPath(jobDir))
}

// ReportPath returns the durable quality report path for a job directory.
func ReportPath(jobDir string) string {
	return filepath.Join(jobDir, ReportFileName)
}
