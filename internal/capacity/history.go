package capacity

import (
	"os"
	"time"

	"sandman/client"
)

// History is the frozen history slice supplied to the pure
// report builder. The daemon reads it once per request/report.
type History struct {
	Configured       bool
	Enabled          bool
	Parsed           ParsedConfig
	Samples          []client.CapacitySample
	Missing          []string
	Truncated        bool
	RetentionWarning string
	StoreError       string
}

func (m *Manager) History() History {
	m.mu.Lock()
	cfg := cloneCapacityConfig(m.cfg)
	parsed := m.parsed
	configured := m.cfgFromDisk
	diags := append([]string(nil), m.stateDiags...)
	warning := m.state.RetentionWarning
	totalTruncated := m.state.Truncated
	m.mu.Unlock()
	in := History{
		Configured:       configured || cfg.History.Enabled,
		Enabled:          cfg.History.Enabled,
		Parsed:           parsed,
		Missing:          diags,
		RetentionWarning: warning,
		Truncated:        totalTruncated,
	}
	if !cfg.History.Enabled {
		return in
	}
	if _, statErr := os.Stat(m.segmentsDir()); statErr == nil {
		loaded, lerr := LoadHistory(m.segmentsDir(), parsed.SampleInterval)
		if lerr != nil {
			in.Missing = append(in.Missing, "capacity.history.storage")
			in.StoreError = lerr.Error()
			return in
		}
		in.Samples = loaded.Samples
		in.Missing = append(in.Missing, loaded.Missing...)
		if loaded.Torn || loaded.Corrupt > 0 {
			in.Truncated = true
		}
	} else if !os.IsNotExist(statErr) {
		in.Missing = append(in.Missing, "capacity.history.storage")
		in.StoreError = statErr.Error()
	}
	in.Missing = uniqueStrings(in.Missing)
	return in
}

// Diagnostics returns bounded cheap history diagnostics from
// the manager state file (no segment scan) for health/doctor surfaces.
type Diagnostics struct {
	Enabled             bool
	Status              string
	LastSampleAt        string
	AgeSeconds          *int64
	SamplesTotal        int64
	DroppedTotal        int64
	ConsecutiveFailures int
	Truncated           bool
	LastErrorCode       string
	RetentionWarning    string
}

func (m *Manager) Diagnostics(now time.Time) Diagnostics {
	out := Diagnostics{Status: "unknown"}
	m.mu.Lock()
	out.Enabled = m.cfg.History.Enabled
	out.SamplesTotal = m.state.SamplesTotal
	out.DroppedTotal = m.state.DroppedSamples
	out.ConsecutiveFailures = m.state.ConsecutiveFailures
	out.Truncated = m.state.Truncated
	out.LastErrorCode = m.state.LastErrorCode
	out.RetentionWarning = m.state.RetentionWarning
	out.LastSampleAt = m.state.LastSuccessAt
	interval := m.parsed.SampleInterval
	if interval <= 0 {
		interval = time.Minute
	}
	maxAge := m.parsed.MaxAge
	if maxAge <= 0 {
		maxAge = 168 * time.Hour
	}
	m.mu.Unlock()
	if !out.Enabled {
		out.Status = "disabled"
		return out
	}
	if out.LastSampleAt == "" {
		out.Status = "insufficient"
		return out
	}
	t, err := time.Parse(time.RFC3339Nano, out.LastSampleAt)
	if err != nil {
		out.Status = "unknown"
		return out
	}
	age := int64(now.Sub(t).Seconds())
	if age < 0 {
		age = 0
	}
	out.AgeSeconds = &age
	if now.Sub(t) > 2*interval || now.Sub(t) > maxAge {
		out.Status = "stale"
		return out
	}
	out.Status = "known"
	return out
}

// HistoryBytes reports the size of retained segments for daemon metrics.
func (m *Manager) HistoryBytes() int64 {
	if m.dir == "" {
		return 0
	}
	segments, _ := listCapacitySegments(m.segmentsDir())
	var n int64
	for _, seg := range segments {
		n += seg.size
	}
	return n
}
