package main

// Disk-pressure detection and safe reclaim: configurable used-percent and
// minimum-free-byte thresholds with hysteresis, admission pause at critical
// pressure, safe retention/GC reclaim at warning/critical pressure, and
// durable status/alerts. Protected authoritative state (job records,
// manifests, deletions, artifacts, backups) is never touched directly; all
// reclaim goes through the retention/GC engine's safety predicates.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/capacity"
	"sandman/internal/statefile"
)

const (
	diskPressureDirName         = "diskpressure"
	diskPressureConfigFileName  = "config.json"
	diskPressureStateFileName   = "state.json"
	diskPressureDefaultWarning  = capacity.DefaultDiskWarning
	diskPressureDefaultCritical = capacity.DefaultDiskCritical
	diskPressureDefaultResume   = 80.0
	diskPressureDefaultReclaim  = "auto"
	diskPressureDefaultInterval = "5m"
	diskPressureReclaimNone     = "none"
	diskPressureReclaimAuto     = "auto"
)

type diskPressureStateFile struct {
	SchemaVersion    int                         `json:"schemaVersion"`
	State            string                      `json:"state,omitempty"`
	PreviousState    string                      `json:"previousState,omitempty"`
	Paused           bool                        `json:"paused,omitempty"`
	Reason           string                      `json:"reason,omitempty"`
	LastEvaluatedAt  string                      `json:"lastEvaluatedAt,omitempty"`
	LastTransitionAt string                      `json:"lastTransitionAt,omitempty"`
	NextReclaimAt    string                      `json:"nextReclaimAt,omitempty"`
	LastReclaim      *client.DiskPressureReclaim `json:"lastReclaim,omitempty"`
	ReclaimCount     int                         `json:"reclaimCount,omitempty"`
	ReclaimFailures  int                         `json:"reclaimFailures,omitempty"`
}

type diskPressureManager struct {
	mu         sync.Mutex
	dir        string
	cfg        client.DiskPressureConfig
	state      diskPressureStateFile
	reclaiming bool
}

func defaultDiskPressureConfig() client.DiskPressureConfig {
	return client.DiskPressureConfig{
		SchemaVersion:   client.DiskPressureSchemaVersion,
		Enabled:         false,
		WarningPercent:  diskPressureDefaultWarning,
		CriticalPercent: diskPressureDefaultCritical,
		ResumePercent:   diskPressureDefaultResume,
		ReclaimMode:     diskPressureDefaultReclaim,
		ReclaimInterval: diskPressureDefaultInterval,
	}
}

func normalizeDiskPressureConfig(cfg *client.DiskPressureConfig) error {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.DiskPressureSchemaVersion
	}
	if cfg.SchemaVersion != client.DiskPressureSchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", cfg.SchemaVersion, client.DiskPressureSchemaVersion)
	}
	if cfg.WarningPercent == 0 {
		cfg.WarningPercent = diskPressureDefaultWarning
	}
	if cfg.CriticalPercent == 0 {
		cfg.CriticalPercent = diskPressureDefaultCritical
	}
	if cfg.ResumePercent == 0 {
		cfg.ResumePercent = diskPressureDefaultResume
	}
	if cfg.ReclaimMode == "" {
		cfg.ReclaimMode = diskPressureDefaultReclaim
	}
	if cfg.ReclaimInterval == "" {
		cfg.ReclaimInterval = diskPressureDefaultInterval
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
	case diskPressureReclaimAuto, diskPressureReclaimNone:
	default:
		return fmt.Errorf("reclaimMode must be %q or %q", diskPressureReclaimAuto, diskPressureReclaimNone)
	}
	if d, err := time.ParseDuration(cfg.ReclaimInterval); err != nil || d <= 0 {
		return fmt.Errorf("reclaimInterval must be a positive duration")
	}
	return nil
}

func (d *daemon) diskPressureManager() (*diskPressureManager, error) {
	if d.state == "" {
		m := &diskPressureManager{cfg: defaultDiskPressureConfig()}
		return m, nil
	}
	rt := d.runtime()
	rt.diskPressureInitMu.Lock()
	defer rt.diskPressureInitMu.Unlock()
	if rt.diskPressureMgr != nil {
		return rt.diskPressureMgr, nil
	}
	m := &diskPressureManager{
		dir:   filepath.Join(d.state, diskPressureDirName),
		cfg:   defaultDiskPressureConfig(),
		state: diskPressureStateFile{SchemaVersion: client.DiskPressureSchemaVersion, State: client.DiskPressureStateNormal},
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, diskPressureConfigFileName)); err == nil {
		var cfg client.DiskPressureConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("disk pressure config: %w", err)
		}
		if err := normalizeDiskPressureConfig(&cfg); err != nil {
			return nil, fmt.Errorf("disk pressure config: %w", err)
		}
		m.cfg = cfg
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("disk pressure config: %w", err)
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, diskPressureStateFileName)); err == nil {
		var st diskPressureStateFile
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("disk pressure state: %w", err)
		}
		if st.SchemaVersion > client.DiskPressureSchemaVersion {
			return nil, fmt.Errorf("disk pressure state: unsupported schemaVersion %d", st.SchemaVersion)
		}
		if st.State == "" {
			st.State = client.DiskPressureStateNormal
		}
		m.state = st
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("disk pressure state: %w", err)
	}
	rt.diskPressureMgr = m
	return m, nil
}

func (m *diskPressureManager) saveConfigLocked() error {
	return statefile.WriteJSON(filepath.Join(m.dir, diskPressureConfigFileName), m.cfg)
}

func (m *diskPressureManager) saveStateLocked() error {
	return statefile.WriteJSON(filepath.Join(m.dir, diskPressureStateFileName), m.state)
}

func computeDiskPressureState(cfg client.DiskPressureConfig, storage client.StorageHealth, prev string) string {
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

func diskPressureReason(cfg client.DiskPressureConfig, storage client.StorageHealth, state string) string {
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

func diskPressureAlerts(st client.DiskPressureStatus) []client.DiskPressureAlert {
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

func (d *daemon) runDiskPressureReclaim(now time.Time) (client.RetentionApplyResult, error) {
	if fn := d.runtime().diskPressureReclaimFn; fn != nil {
		return fn(now)
	}
	return d.applyRetention(true, now)
}

func cloneDiskPressureStatus(src client.DiskPressureStatus) client.DiskPressureStatus {
	out := src
	if src.LastReclaim != nil {
		rc := *src.LastReclaim
		rc.Errors = append([]string(nil), src.LastReclaim.Errors...)
		rc.Skipped = append([]string(nil), src.LastReclaim.Skipped...)
		out.LastReclaim = &rc
	}
	out.Alerts = append([]client.DiskPressureAlert(nil), src.Alerts...)
	return out
}

func (m *diskPressureManager) statusLocked(now time.Time, storage client.StorageHealth) client.DiskPressureStatus {
	st := client.DiskPressureStatus{
		SchemaVersion:    client.DiskPressureSchemaVersion,
		GeneratedAt:      now.UTC().Format(time.RFC3339Nano),
		Enabled:          m.cfg.Enabled,
		State:            m.state.State,
		PreviousState:    m.state.PreviousState,
		PausedAdmissions: m.state.Paused,
		Reason:           m.state.Reason,
		Config:           m.cfg,
		Storage:          storage,
		LastEvaluatedAt:  m.state.LastEvaluatedAt,
		LastTransitionAt: m.state.LastTransitionAt,
		ReclaimCount:     m.state.ReclaimCount,
		ReclaimFailures:  m.state.ReclaimFailures,
		Alerts:           []client.DiskPressureAlert{},
	}
	if m.state.LastReclaim != nil {
		rc := *m.state.LastReclaim
		rc.Errors = append([]string(nil), m.state.LastReclaim.Errors...)
		rc.Skipped = append([]string(nil), m.state.LastReclaim.Skipped...)
		st.LastReclaim = &rc
	}
	st.Alerts = diskPressureAlerts(st)
	return st
}

func (d *daemon) evaluateDiskPressure(now time.Time, allowReclaim, forceReclaim bool) (client.DiskPressureStatus, error) {
	m, err := d.diskPressureManager()
	if err != nil {
		return client.DiskPressureStatus{}, err
	}
	storage := d.storageHealth()
	m.mu.Lock()
	prev := m.state.State
	next := computeDiskPressureState(m.cfg, storage, prev)
	if next == "" {
		next = client.DiskPressureStateNormal
	}
	transitioned := prev != next
	if transitioned {
		m.state.PreviousState = prev
		m.state.LastTransitionAt = now.UTC().Format(time.RFC3339Nano)
	}
	m.state.State = next
	m.state.Paused = m.cfg.Enabled && next == client.DiskPressureStateCritical
	m.state.Reason = diskPressureReason(m.cfg, storage, next)
	m.state.LastEvaluatedAt = now.UTC().Format(time.RFC3339Nano)
	pressure := m.cfg.Enabled && (next == client.DiskPressureStateWarning || next == client.DiskPressureStateCritical)
	due := true
	if m.state.NextReclaimAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, m.state.NextReclaimAt); err == nil && now.Before(t) {
			due = false
		}
	}
	needReclaim := false
	if allowReclaim && !m.reclaiming {
		switch {
		case forceReclaim:
			needReclaim = true
		case m.cfg.Enabled && m.cfg.ReclaimMode == diskPressureReclaimAuto && pressure && due:
			needReclaim = true
		}
	}
	if needReclaim {
		m.reclaiming = true
	}
	shouldPersist := transitioned || needReclaim || m.cfg.Enabled
	if shouldPersist {
		if err := m.saveStateLocked(); err != nil {
			m.reclaiming = false
			m.mu.Unlock()
			return client.DiskPressureStatus{}, fmt.Errorf("persist disk pressure state: %w", err)
		}
	}
	m.mu.Unlock()

	if needReclaim {
		trigger := "manual"
		if !forceReclaim {
			trigger = next
		}
		at := now.UTC().Format(time.RFC3339Nano)
		res, rerr := d.runDiskPressureReclaim(now)
		reclaim := &client.DiskPressureReclaim{
			At: at, Trigger: trigger, StateBefore: next, Applied: res.Applied,
			TotalRemoved: res.TotalRemoved, ReclaimedBytes: res.ReclaimedBytes,
			Errors: append([]string(nil), res.Errors...), Skipped: append([]string(nil), res.Skipped...),
		}
		if rerr != nil {
			reclaim.Error = rerr.Error()
		}
		m.mu.Lock()
		m.reclaiming = false
		m.state.LastReclaim = reclaim
		m.state.ReclaimCount++
		if rerr != nil {
			m.state.ReclaimFailures++
		}
		interval, perr := time.ParseDuration(m.cfg.ReclaimInterval)
		if perr != nil || interval <= 0 {
			interval = 5 * time.Minute
		}
		m.state.NextReclaimAt = now.UTC().Add(interval).Format(time.RFC3339Nano)
		_ = m.saveStateLocked()
		m.mu.Unlock()
	}

	m.mu.Lock()
	out := m.statusLocked(now, storage)
	m.mu.Unlock()
	return cloneDiskPressureStatus(out), nil
}

func (d *daemon) setDiskPressureConfig(cfg client.DiskPressureConfig) (client.DiskPressureStatus, error) {
	if err := normalizeDiskPressureConfig(&cfg); err != nil {
		return client.DiskPressureStatus{}, err
	}
	m, err := d.diskPressureManager()
	if err != nil {
		return client.DiskPressureStatus{}, err
	}
	m.mu.Lock()
	old := m.cfg
	m.cfg = cfg
	if !cfg.Enabled {
		m.state.State = client.DiskPressureStateNormal
		m.state.Paused = false
		m.state.NextReclaimAt = ""
	}
	if err := m.saveConfigLocked(); err != nil {
		m.cfg = old
		m.mu.Unlock()
		return client.DiskPressureStatus{}, err
	}
	m.mu.Unlock()
	return d.evaluateDiskPressure(time.Now(), false, false)
}

func (d *daemon) diskPressureStatusNow() (client.DiskPressureStatus, error) {
	return d.evaluateDiskPressure(time.Now(), false, false)
}

func (d *daemon) startDiskPressureMonitor() {
	if d.state == "" {
		return
	}
	rt := d.runtime()
	rt.diskPressureInitMu.Lock()
	if rt.diskPressureStarted {
		rt.diskPressureInitMu.Unlock()
		return
	}
	rt.diskPressureStarted = true
	rt.diskPressureInitMu.Unlock()
	go guard(func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for now := range ticker.C {
			_, _ = d.evaluateDiskPressure(now, true, false)
		}
	})
}

type daemonJobDiskPressure struct{ d *daemon }

func (g daemonJobDiskPressure) Check(pl pipelineRec, rec *jobRec) error {
	st, err := g.d.evaluateDiskPressure(time.Now(), true, false)
	if err != nil {
		return fmt.Errorf("disk_pressure_evaluation: %w", err)
	}
	if !st.PausedAdmissions {
		return nil
	}
	if rec != nil {
		rec.DiskPressure = &client.DiskPressureDecision{
			SchemaVersion: client.DiskPressureSchemaVersion,
			Paused:        true,
			State:         st.State,
			Reason:        st.Reason,
			UsedPercent:   st.Storage.UsedPercent,
			FreeBytes:     st.Storage.FreeBytes,
			ResumePercent: st.Config.ResumePercent,
		}
	}
	return fmt.Errorf("disk_pressure_paused: %s", strings.TrimSpace(st.Reason))
}
