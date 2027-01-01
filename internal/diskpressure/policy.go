package diskpressure

import (
	"fmt"
	"time"

	"sandman/client"
	"sandman/internal/capacity"
)

const (
	defaultResume   = 80.0
	defaultInterval = "5m"
	reclaimNone     = "none"
	reclaimAuto     = "auto"
)

func defaultConfig() client.DiskPressureConfig {
	return client.DiskPressureConfig{
		SchemaVersion:   client.DiskPressureSchemaVersion,
		Enabled:         false,
		WarningPercent:  capacity.DefaultDiskWarning,
		CriticalPercent: capacity.DefaultDiskCritical,
		ResumePercent:   defaultResume,
		ReclaimMode:     reclaimAuto,
		ReclaimInterval: defaultInterval,
	}
}

func normalizeConfig(cfg *client.DiskPressureConfig) error {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.DiskPressureSchemaVersion
	}
	if cfg.SchemaVersion != client.DiskPressureSchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", cfg.SchemaVersion, client.DiskPressureSchemaVersion)
	}
	if cfg.WarningPercent == 0 {
		cfg.WarningPercent = capacity.DefaultDiskWarning
	}
	if cfg.CriticalPercent == 0 {
		cfg.CriticalPercent = capacity.DefaultDiskCritical
	}
	if cfg.ResumePercent == 0 {
		cfg.ResumePercent = defaultResume
	}
	if cfg.ReclaimMode == "" {
		cfg.ReclaimMode = reclaimAuto
	}
	if cfg.ReclaimInterval == "" {
		cfg.ReclaimInterval = defaultInterval
	}
	if cfg.MinFreeBytes < 0 {
		return fmt.Errorf("minFreeBytes must be non-negative")
	}
	if cfg.ResumePercent < 0 || cfg.WarningPercent <= 0 || cfg.CriticalPercent <= 0 || cfg.CriticalPercent > 100 || cfg.WarningPercent > 100 {
		return fmt.Errorf("percent thresholds must be within (0,100]")
	}
	if cfg.ResumePercent >= cfg.WarningPercent || cfg.WarningPercent >= cfg.CriticalPercent {
		return fmt.Errorf("thresholds must satisfy resumePercent < warningPercent < criticalPercent")
	}
	switch cfg.ReclaimMode {
	case reclaimAuto, reclaimNone:
	default:
		return fmt.Errorf("reclaimMode must be %q or %q", reclaimAuto, reclaimNone)
	}
	if d, err := time.ParseDuration(cfg.ReclaimInterval); err != nil || d <= 0 {
		return fmt.Errorf("reclaimInterval must be a positive duration")
	}
	return nil
}

func computeState(cfg client.DiskPressureConfig, storage client.StorageHealth, prev string) string {
	if !cfg.Enabled {
		return client.DiskPressureStateNormal
	}
	if !storage.Known {
		return client.DiskPressureStateUnknown
	}
	critical := storage.UsedPercent >= cfg.CriticalPercent ||
		(cfg.MinFreeBytes > 0 && storage.FreeBytes <= cfg.MinFreeBytes)
	warning := storage.UsedPercent >= cfg.WarningPercent
	switch {
	case critical:
		return client.DiskPressureStateCritical
	case warning:
		return client.DiskPressureStateWarning
	case prev == client.DiskPressureStateCritical || prev == client.DiskPressureStateWarning:
		if storage.UsedPercent > cfg.ResumePercent {
			return prev
		}
		return client.DiskPressureStateNormal
	default:
		return client.DiskPressureStateNormal
	}
}

func reason(cfg client.DiskPressureConfig, storage client.StorageHealth, state string) string {
	if !cfg.Enabled {
		return "disk pressure detection is disabled"
	}
	if !storage.Known {
		return "state filesystem capacity could not be read"
	}
	switch state {
	case client.DiskPressureStateCritical:
		return fmt.Sprintf("state filesystem is %.1f%% used (critical %.0f%%, free %d bytes); admissions paused",
			storage.UsedPercent, cfg.CriticalPercent, storage.FreeBytes)
	case client.DiskPressureStateWarning:
		return fmt.Sprintf("state filesystem is %.1f%% used (warning %.0f%%, free %d bytes); safe reclaim active",
			storage.UsedPercent, cfg.WarningPercent, storage.FreeBytes)
	default:
		return fmt.Sprintf("state filesystem is %.1f%% used (resume %.0f%%, free %d bytes)",
			storage.UsedPercent, cfg.ResumePercent, storage.FreeBytes)
	}
}

func alerts(st client.DiskPressureStatus) []client.DiskPressureAlert {
	base := client.DiskPressureAlert{
		Code: "disk_pressure", Title: "State filesystem disk pressure",
		Owner: "storage-on-call", Runbook: "docs/operations/runbook-alerts.md#disk-pressure",
	}
	switch {
	case !st.Enabled:
		base.Status, base.Severity = "healthy", "info"
		base.Reason = "disk pressure detection is disabled"
	case st.State == client.DiskPressureStateUnknown:
		base.Status, base.Severity = "unknown", "warning"
		base.Reason = st.Reason
	case st.State == client.DiskPressureStateCritical:
		base.Status, base.Severity = "critical", "critical"
		base.Reason = st.Reason
	case st.State == client.DiskPressureStateWarning:
		base.Status, base.Severity = "warning", "warning"
		base.Reason = st.Reason
	default:
		base.Status, base.Severity = "healthy", "info"
		base.Reason = st.Reason
	}
	return []client.DiskPressureAlert{base}
}

// AdmissionDecision records the evidence behind a paused job.
func AdmissionDecision(st client.DiskPressureStatus) *client.DiskPressureDecision {
	if !st.PausedAdmissions {
		return nil
	}
	return &client.DiskPressureDecision{
		SchemaVersion: client.DiskPressureSchemaVersion,
		Paused:        true,
		State:         st.State,
		Reason:        st.Reason,
		UsedPercent:   st.Storage.UsedPercent,
		FreeBytes:     st.Storage.FreeBytes,
		ResumePercent: st.Config.ResumePercent,
	}
}
