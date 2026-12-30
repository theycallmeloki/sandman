// Package quota owns durable resource reservations, admission decisions,
// queued jobs and quota status. The daemon supplies job and workspace state.
package quota

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"sandman/client"
	"sandman/internal/statefile"
)

const (
	configFileName = "config.json"
	stateFileName  = "state.json"
)

type stateFile struct {
	SchemaVersion int                              `json:"schemaVersion"`
	Active        map[string]client.QuotaActiveJob `json:"active"`
}

// Manager serializes admission with durable reservation and configuration updates.
type Manager struct {
	mu      sync.Mutex
	dir     string
	cfg     client.QuotaConfig
	active  map[string]client.QuotaActiveJob
	waiters map[string]client.QuotaWaitingJob
	waitCh  chan struct{}
}

func defaultConfig() client.QuotaConfig {
	return client.QuotaConfig{
		SchemaVersion:    client.QuotaSchemaVersion,
		DefaultAdmission: Refuse,
	}
}

// Open restores durable accounting. Reconcile checks whether each saved job
// remains active and can fill missing ownership information on legacy jobs.
func Open(dir string, reconcile func(*client.QuotaActiveJob) bool) (*Manager, error) {
	m := &Manager{
		dir:     dir,
		cfg:     defaultConfig(),
		active:  map[string]client.QuotaActiveJob{},
		waiters: map[string]client.QuotaWaitingJob{},
		waitCh:  make(chan struct{}),
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, configFileName)); err == nil {
		var cfg client.QuotaConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("quotas config: %w", err)
		}
		if err := validateConfig(&cfg); err != nil {
			return nil, fmt.Errorf("quotas config: %w", err)
		}
		m.cfg = cfg
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("quotas config: %w", err)
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, stateFileName)); err == nil {
		var st stateFile
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("quotas state: %w", err)
		}
		for id, res := range st.Active {
			if res.JobID == "" {
				res.JobID = id
			}
			if reconcile == nil || reconcile(&res) {
				m.active[res.JobID] = res
			}
		}
		if len(m.active) != len(st.Active) {
			if err := m.saveStateLocked(); err != nil {
				return nil, fmt.Errorf("quotas state reconcile: %w", err)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("quotas state: %w", err)
	}
	return m, nil
}

func (m *Manager) saveStateLocked() error {
	st := stateFile{SchemaVersion: client.QuotaSchemaVersion, Active: m.active}
	return statefile.WriteJSON(filepath.Join(m.dir, stateFileName), st)
}

func (m *Manager) broadcastLocked() {
	close(m.waitCh)
	m.waitCh = make(chan struct{})
}

// SetConfig persists a new configuration and wakes waiting jobs to re-evaluate.
func (m *Manager) SetConfig(cfg client.QuotaConfig) error {
	if err := validateConfig(&cfg); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg = cloneConfig(cfg)
	if err := statefile.WriteJSON(filepath.Join(m.dir, configFileName), cfg); err != nil {
		return err
	}
	m.cfg = cfg
	m.broadcastLocked()
	return nil
}
