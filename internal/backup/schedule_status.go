package backup

import (
	"fmt"
	"time"

	"sandman/client"
)

const (
	backupScheduleAlertCode  = "backup_schedule"
	backupScheduleAlertTitle = "Scheduled backup failed"
	backupScheduleOwner      = "data-on-call"
	backupScheduleRunbook    = "docs/operations/backup.md#alerts"
)

func scheduleAlert(cfg client.BackupScheduleConfig, st scheduleState) client.BackupScheduleAlert {
	alert := client.BackupScheduleAlert{
		Code:     backupScheduleAlertCode,
		Title:    backupScheduleAlertTitle,
		Status:   client.AlertStatusHealthy,
		Severity: client.AlertSeverityInfo,
		Owner:    backupScheduleOwner,
		Runbook:  backupScheduleRunbook,
	}
	switch {
	case st.ConsecutiveFailures >= 2:
		alert.Status = client.AlertStatusCritical
		alert.Severity = client.AlertSeverityCritical
		code := st.LastFailureCode
		if code == "" {
			code = "unknown"
		}
		alert.Reason = fmt.Sprintf("backup schedule failed %d consecutive times (%s)", st.ConsecutiveFailures, code)
	case st.ConsecutiveFailures == 1:
		alert.Status = client.AlertStatusWarning
		alert.Severity = client.AlertSeverityWarning
		code := st.LastFailureCode
		if code == "" {
			code = "unknown"
		}
		alert.Reason = fmt.Sprintf("backup schedule run failed (%s)", code)
	case !cfg.Enabled:
		alert.Reason = "backup schedule is disabled"
	case st.LastRunStatus == "":
		alert.Status = client.AlertStatusUnknown
		alert.Reason = "backup schedule enabled; no run recorded yet"
	default:
		alert.Reason = "last backup run succeeded"
	}
	return alert
}

// Status reads a consistent config/history pair. The filesystem scan is
// outside the schedule lock, since archive publication also runs separately.
func (s *ScheduleStore) Status(now time.Time, running bool) (client.BackupScheduleStatus, error) {
	s.mu.Lock()
	cfg, err := s.Config()
	if err != nil {
		s.mu.Unlock()
		return client.BackupScheduleStatus{}, &ScheduleStorageError{"backup schedule configuration is corrupt or unreadable", err}
	}
	st := s.state()
	s.mu.Unlock()
	artifacts, err := s.artifacts()
	if err != nil {
		return client.BackupScheduleStatus{}, &ScheduleStorageError{"backup schedule artifacts are unreadable", err}
	}
	orderScheduleArtifacts(artifacts)
	list := make([]client.BackupScheduleArtifact, 0, len(artifacts))
	for _, a := range artifacts {
		list = append(list, client.BackupScheduleArtifact{Name: a.Name, Bytes: a.Size, ModifiedAt: a.ModTime.UTC().Format(time.RFC3339Nano)})
	}
	runs := st.Runs
	if runs == nil {
		runs = []client.BackupScheduleRun{}
	}

	return client.BackupScheduleStatus{
		SchemaVersion:       scheduleSchemaVersion,
		GeneratedAt:         now.UTC().Format(time.RFC3339Nano),
		Config:              cfg,
		Running:             running,
		NextRunAt:           st.NextRunAt,
		LastRunAt:           st.LastRunAt,
		LastRunTrigger:      st.LastRunTrigger,
		LastRunStatus:       st.LastRunStatus,
		LastSuccessAt:       st.LastSuccessAt,
		LastFailureAt:       st.LastFailureAt,
		LastFailureCode:     st.LastFailureCode,
		LastFailureReason:   st.LastFailureReason,
		LastVerification:    st.LastVerification,
		LastArtifact:        st.LastArtifact,
		LastArtifactBytes:   st.LastArtifactBytes,
		LastDurationMs:      st.LastDurationMs,
		LastPruned:          st.LastPruned,
		ConsecutiveFailures: st.ConsecutiveFailures,
		Runs:                runs,
		Artifacts:           list,
		Alert:               scheduleAlert(cfg, st),
	}, nil
}
