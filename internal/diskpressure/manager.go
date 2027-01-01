// Package diskpressure evaluates filesystem pressure and schedules safe
// reclamation. The daemon provides capacity samples and the retention engine.
package diskpressure

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/statefile"
)

const (
	configName = "config.json"
	stateName  = "state.json"
)

type stateFile struct {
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

type Manager struct {
	mu         sync.Mutex
	dir        string
	cfg        client.DiskPressureConfig
	state      stateFile
	reclaiming bool
}

// Open loads persisted thresholds and hysteresis history. An empty directory
// selects an in-memory manager.
func Open(dir string) (*Manager, error) {
	m := &Manager{
		dir:   dir,
		cfg:   defaultConfig(),
		state: stateFile{SchemaVersion: client.DiskPressureSchemaVersion, State: client.DiskPressureStateNormal},
	}

	if dir == "" {
		return m, nil
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, configName)); err == nil {
		var cfg client.DiskPressureConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("disk pressure config: %w", err)
		}
		if err := normalizeConfig(&cfg); err != nil {
			return nil, fmt.Errorf("disk pressure config: %w", err)
		}
		m.cfg = cfg
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("disk pressure config: %w", err)
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, stateName)); err == nil {
		var st stateFile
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
	return m, nil
}

func (m *Manager) SetConfig(cfg client.DiskPressureConfig) error {
	if err := normalizeConfig(&cfg); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dir != "" {
		if err := statefile.WriteJSON(filepath.Join(m.dir, configName), cfg); err != nil {
			return err
		}
	}
	m.cfg = cfg
	if !cfg.Enabled {
		m.state.State = client.DiskPressureStateNormal
		m.state.Paused = false
		m.state.NextReclaimAt = ""
	}
	return nil
}

func (m *Manager) saveStateLocked(st stateFile) error {
	if m.dir == "" {
		return nil
	}
	return statefile.WriteJSON(filepath.Join(m.dir, stateName), st)
}

func (m *Manager) statusLocked(now time.Time, storage client.StorageHealth) client.DiskPressureStatus {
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
	}
	if m.state.LastReclaim != nil {
		rc := *m.state.LastReclaim
		rc.Errors = append([]string(nil), m.state.LastReclaim.Errors...)
		rc.Skipped = append([]string(nil), m.state.LastReclaim.Skipped...)
		st.LastReclaim = &rc
	}
	st.Alerts = alerts(st)
	return st
}
