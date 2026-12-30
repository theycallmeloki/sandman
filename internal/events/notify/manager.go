// Package notify persists notification integrations and their delivery queue.
// Callers supply secret lookup and drive retries through Manager.ProcessDue.
package notify

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/statefile"
)

type deliveryRecord struct {
	client.NotificationDelivery
	Event client.NotificationEvent `json:"event"`
}

type stateFile struct {
	SchemaVersion int                        `json:"schemaVersion"`
	Deliveries    map[string]*deliveryRecord `json:"deliveries"`
}

// Options provides daemon-owned secret lookup and optional transport and clock overrides.
type Options struct {
	Resolve    func(string) (string, error)
	Now        func() time.Time
	HTTPClient *http.Client
	SendEmail  func(host string, port int, username, password, from string, to []string, msg []byte) error
}

type Manager struct {
	mu            sync.Mutex
	dir           string
	cfg           client.NotificationConfig
	configVersion uint64
	deliveries    map[string]*deliveryRecord
	processing    map[string]bool
	resolve       func(string) (string, error)
	now           func() time.Time
	httpClient    *http.Client
	emailSend     func(host string, port int, username, password, from string, to []string, msg []byte) error
}

func (m *Manager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// Open restores the notification configuration and pending deliveries.
func Open(dir string, opts Options) (*Manager, error) {
	if opts.Resolve == nil {
		return nil, fmt.Errorf("notification secret resolver is required")
	}
	m := &Manager{
		dir:        dir,
		cfg:        defaultConfig(),
		deliveries: map[string]*deliveryRecord{},
		processing: map[string]bool{},
		resolve:    opts.Resolve,
		now:        opts.Now,
		httpClient: opts.HTTPClient,
		emailSend:  opts.SendEmail,
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, configName)); err == nil {
		var cfg client.NotificationConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("notifications config: %w", err)
		}
		if err := normalizeConfig(&cfg); err != nil {
			return nil, fmt.Errorf("notifications config: %w", err)
		}
		m.cfg = cfg
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("notifications config: %w", err)
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, stateName)); err == nil {
		var st stateFile
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("notifications state: %w", err)
		}
		if st.SchemaVersion > client.NotificationSchemaVersion {
			return nil, fmt.Errorf("notifications state: unsupported schemaVersion %d", st.SchemaVersion)
		}
		for id, rec := range st.Deliveries {
			if rec == nil {
				continue
			}
			if rec.ID == "" {
				rec.ID = id
			}
			if rec.Status == "" {
				rec.Status = "pending"
			}
			if rec.Attempts < 0 {
				rec.Attempts = 0
			}
			if rec.MaxAttempts <= 0 {
				rec.MaxAttempts = m.cfg.MaxAttempts
			}
			m.deliveries[id] = rec
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("notifications state: %w", err)
	}
	return m, nil
}

func (m *Manager) persistStateLocked() error {
	st := stateFile{
		SchemaVersion: client.NotificationSchemaVersion,
		Deliveries:    m.deliveries,
	}

	return statefile.WriteJSON(filepath.Join(m.dir, stateName), st)
}

func (m *Manager) saveConfigLocked() error {
	return statefile.WriteJSON(filepath.Join(m.dir, configName), m.cfg)
}

func (m *Manager) SetConfig(cfg client.NotificationConfig) (client.NotificationStatus, error) {
	cfg = cloneConfig(cfg)
	if err := normalizeConfig(&cfg); err != nil {
		return client.NotificationStatus{}, err
	}
	m.mu.Lock()
	old := m.cfg
	m.cfg = cfg
	if err := m.saveConfigLocked(); err != nil {
		m.cfg = old
		m.mu.Unlock()
		return client.NotificationStatus{}, err
	}
	m.configVersion++
	m.mu.Unlock()
	return m.Status(), nil
}

func (m *Manager) Status() client.NotificationStatus {
	if m == nil {
		cfg := defaultConfig()
		return client.NotificationStatus{
			SchemaVersion: client.NotificationSchemaVersion,
			GeneratedAt:   time.Now().UTC().Format(time.RFC3339Nano),
			Enabled:       false,
			Config:        cfg,
			Deliveries:    []client.NotificationDelivery{},
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := client.NotificationStatus{
		SchemaVersion: client.NotificationSchemaVersion,
		GeneratedAt:   m.clock().UTC().Format(time.RFC3339Nano),
		Enabled:       m.cfg.Enabled,
		Config:        cloneConfig(m.cfg),
		Deliveries:    []client.NotificationDelivery{},
	}
	for _, rec := range m.deliveries {
		switch rec.Status {
		case "pending":
			st.Pending++
		case "delivered":
			st.Delivered++
		case "dead":
			st.Dead++
		}
		st.Deliveries = append(st.Deliveries, rec.NotificationDelivery)
	}
	sort.Slice(st.Deliveries, func(i, j int) bool {
		if st.Deliveries[i].CreatedAt != st.Deliveries[j].CreatedAt {
			return st.Deliveries[i].CreatedAt < st.Deliveries[j].CreatedAt
		}
		return st.Deliveries[i].ID < st.Deliveries[j].ID
	})
	return st
}
