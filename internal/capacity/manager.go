package capacity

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

type capacityStateFile struct {
	SchemaVersion       int    `json:"schemaVersion"`
	LastAttemptAt       string `json:"lastAttemptAt,omitempty"`
	LastSuccessAt       string `json:"lastSuccessAt,omitempty"`
	ConsecutiveFailures int    `json:"consecutiveFailures,omitempty"`
	DroppedSamples      int64  `json:"droppedSamples,omitempty"`
	SamplesTotal        int64  `json:"samplesTotal,omitempty"`
	LastErrorCode       string `json:"lastErrorCode,omitempty"`
	LastSampleBytes     int64  `json:"lastSampleBytes,omitempty"`
	Truncated           bool   `json:"truncated,omitempty"`
	RetentionWarning    string `json:"retentionWarning,omitempty"`
}

type Manager struct {
	mu sync.Mutex

	dir         string
	cfg         client.CapacityConfig
	parsed      ParsedConfig
	state       capacityStateFile
	stateDiags  []string
	sampling    bool
	nextDue     time.Time
	cfgFromDisk bool
}

// Open loads persisted configuration and collector state without scanning history.
// An empty directory selects the in-memory defaults.
func Open(dir string) (*Manager, error) {
	if dir == "" {
		cfg := DefaultConfig()
		parsed, _ := NormalizeConfig(&cfg)
		return &Manager{cfg: cfg, parsed: parsed}, nil
	}
	m := &Manager{
		dir:   dir,
		cfg:   DefaultConfig(),
		state: capacityStateFile{SchemaVersion: client.CapacityHistorySchemaVersion},
	}
	m.parsed, _ = NormalizeConfig(&m.cfg)
	cfgPath := filepath.Join(m.dir, ConfigFileName)
	if raw, err := os.ReadFile(cfgPath); err == nil {
		cfg, parsed, derr := DecodeConfig(raw)
		if derr != nil {
			return nil, fmt.Errorf("capacity config: %w", derr)
		}
		m.cfg, m.parsed, m.cfgFromDisk = cfg, parsed, true
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("capacity config: %w", err)
	}
	statePath := filepath.Join(m.dir, capacityStateFileName)
	if raw, err := os.ReadFile(statePath); err == nil {
		var st capacityStateFile
		if uerr := json.Unmarshal(raw, &st); uerr != nil || st.SchemaVersion > client.CapacityHistorySchemaVersion {
			m.state = capacityStateFile{SchemaVersion: client.CapacityHistorySchemaVersion}
			m.stateDiags = append(m.stateDiags, "capacity.history.state_corrupt")
		} else {
			if st.SchemaVersion == 0 {
				st.SchemaVersion = client.CapacityHistorySchemaVersion
			}
			m.state = st
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("capacity state: %w", err)
	}

	return m, nil
}

func (m *Manager) Config() client.CapacityConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneCapacityConfig(m.cfg)
}

func (m *Manager) SetConfig(cfg client.CapacityConfig) (client.CapacityConfig, error) {
	parsed, err := NormalizeConfig(&cfg)
	if err != nil {
		return client.CapacityConfig{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Persist collector state first so a failure cannot publish a config
	// that the running daemon rejected. Only advance the schedule on success.
	if m.dir != "" {
		if err := m.saveStateLocked(); err != nil {
			return client.CapacityConfig{}, err
		}
		if err := statefile.WriteJSON(filepath.Join(m.dir, ConfigFileName), cfg); err != nil {
			return client.CapacityConfig{}, err
		}
	}
	if !cfg.History.Enabled {
		m.nextDue = time.Time{}
	} else if !m.cfg.History.Enabled || parsed.SampleInterval != m.parsed.SampleInterval {
		m.nextDue = time.Now().Add(parsed.SampleInterval)
	}
	m.cfg, m.parsed = cloneCapacityConfig(cfg), parsed
	m.cfgFromDisk = true
	return cloneCapacityConfig(m.cfg), nil
}

func (m *Manager) saveStateLocked() error {
	if m.dir == "" {
		return nil
	}
	return statefile.WriteJSON(filepath.Join(m.dir, capacityStateFileName), m.state)
}

func (m *Manager) segmentsDir() string {
	return filepath.Join(m.dir, HistoryDirName, SegmentsDirName)
}

// Due tracks the first eligible sampling time after startup or enablement.
func (m *Manager) Due(now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	enabled := m.cfg.History.Enabled
	interval := m.parsed.SampleInterval
	if interval <= 0 {
		interval = time.Minute
	}
	if enabled && m.nextDue.IsZero() {
		m.nextDue = now.Add(interval)
	}
	return enabled && !m.sampling && !now.Before(m.nextDue)
}
