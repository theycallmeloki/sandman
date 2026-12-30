package capacity

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"sandman/client"
)

// ---- history query ----

type capacityScopeFilter struct {
	raw   string
	scope string
	name  string
	host  string
}

func parseCapacityScopeFilter(raw string) (capacityScopeFilter, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return capacityScopeFilter{}, nil
	}
	parts := strings.Split(s, "/")
	switch parts[0] {
	case "fleet":
		if len(parts) != 1 {
			return capacityScopeFilter{}, fmt.Errorf("%w: fleet scope takes no name", ErrInvalidFilter)
		}
		return capacityScopeFilter{raw: "fleet", scope: "fleet"}, nil
	case "workspace", "project", "pipeline":
		if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
			return capacityScopeFilter{}, fmt.Errorf("%w: scope %q requires one name", ErrInvalidFilter, parts[0])
		}
		return capacityScopeFilter{raw: parts[0] + "/" + parts[1], scope: parts[0], name: parts[1]}, nil
	case "environment":
		if len(parts) != 3 || strings.TrimSpace(parts[1]) == "" || strings.TrimSpace(parts[2]) == "" {
			return capacityScopeFilter{}, fmt.Errorf("%w: environment scope requires workspace/environment", ErrInvalidFilter)
		}
		return capacityScopeFilter{raw: "environment/" + parts[1] + "/" + parts[2], scope: "environment", name: parts[1] + "/" + parts[2]}, nil
	case "host":
		if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
			return capacityScopeFilter{}, fmt.Errorf("%w: host scope requires one name", ErrInvalidFilter)
		}
		return capacityScopeFilter{raw: "host/" + parts[1], scope: "host", host: parts[1]}, nil
	default:
		return capacityScopeFilter{}, fmt.Errorf("%w: scope must be fleet, workspace/<name>, environment/<ws>/<env>, project/<name>, pipeline/<name>, or host/<name>", ErrInvalidFilter)
	}
}

func parseCapacityTimeFilter(raw string, now time.Time, label string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("%w: %s duration must be non-negative", ErrInvalidFilter, label)
		}
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("%w: %s must be RFC3339 or a Go duration", ErrInvalidFilter, label)
}

func filterCapacitySample(sample client.CapacitySample, f capacityScopeFilter) (client.CapacitySample, bool) {
	if f.scope == "" || f.scope == "fleet" {
		return sample, true
	}
	out := sample
	out.Scopes = []client.CapacitySampleScope{}
	out.Hosts = []client.CapacitySampleHost{}
	if f.scope == "host" {
		for _, h := range sample.Hosts {
			if h.Name == f.host {
				out.Hosts = append(out.Hosts, h)
			}
		}
		return out, len(out.Hosts) > 0
	}
	for _, sc := range sample.Scopes {
		if sc.Scope == f.scope && sc.Name == f.name {
			out.Scopes = append(out.Scopes, sc)
		}
	}
	return out, len(out.Scopes) > 0
}

func (m *Manager) Query(q client.CapacityHistoryQuery, now time.Time) (client.CapacityHistoryResponse, error) {
	m.mu.Lock()
	parsed := m.parsed
	m.mu.Unlock()
	since, err := parseCapacityTimeFilter(q.Since, now, "since")
	if err != nil {
		return client.CapacityHistoryResponse{}, err
	}
	until, err := parseCapacityTimeFilter(q.Until, now, "until")
	if err != nil {
		return client.CapacityHistoryResponse{}, err
	}
	if !since.IsZero() && !until.IsZero() && until.Before(since) {
		return client.CapacityHistoryResponse{}, fmt.Errorf("%w: until must not precede since", ErrInvalidFilter)
	}
	scopeFilter, err := parseCapacityScopeFilter(q.Scope)
	if err != nil {
		return client.CapacityHistoryResponse{}, err
	}
	limit := q.Limit
	if limit < 0 {
		return client.CapacityHistoryResponse{}, fmt.Errorf("%w: limit must be positive", ErrInvalidFilter)
	}
	if limit == 0 {
		limit = capacityHistoryPageDefault
	}
	clamped := false
	if limit > capacityHistoryPageMax {
		limit = capacityHistoryPageMax
		clamped = true
	}
	dir := m.segmentsDir()
	resp := client.CapacityHistoryResponse{
		SchemaVersion:  client.CapacityHistorySchemaVersion,
		GeneratedAt:    now.UTC().Format(time.RFC3339Nano),
		Since:          strings.TrimSpace(q.Since),
		Until:          strings.TrimSpace(q.Until),
		Scope:          scopeFilter.raw,
		Limit:          limit,
		SampleInterval: parsed.SampleInterval.String(),
		Points:         []client.CapacitySample{},
		Missing:        []string{},
		Gaps:           []client.CapacityHistoryGap{},
	}
	loaded, lerr := LoadHistory(dir, parsed.SampleInterval)
	if lerr != nil {
		if errors.Is(lerr, ErrNewerVersion) {
			return client.CapacityHistoryResponse{}, &Error{Code: "capacity_history_incompatible", Message: lerr.Error()}
		}
		return client.CapacityHistoryResponse{}, &Error{Code: "capacity_history_read_failed", Message: fmt.Sprintf("read capacity history: %v", lerr)}
	}
	resp.Missing = append(resp.Missing, loaded.Missing...)
	var filtered []client.CapacitySample
	for _, s := range loaded.Samples {
		at := parseCapacityTime(s.CollectedAt)
		if !since.IsZero() && at.Before(since) {
			continue
		}
		if !until.IsZero() && at.After(until) {
			continue
		}
		fs, ok := filterCapacitySample(s, scopeFilter)
		if !ok {
			continue
		}
		filtered = append(filtered, fs)
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
		resp.Truncated = true
		resp.Missing = append(resp.Missing, "capacity.history.truncated")
	}
	if filtered == nil {
		filtered = []client.CapacitySample{}
	}
	if clamped {
		resp.Truncated = true
		resp.Missing = append(resp.Missing, "capacity.history.truncated")
	}
	for _, s := range filtered {
		if s.Truncated {
			resp.Truncated = true
			resp.Missing = append(resp.Missing, "capacity.history.truncated")
		}
	}
	resp.Points = filtered
	resp.Gaps = capacityHistoryGaps(filtered, parsed.SampleInterval)
	resp.Missing = uniqueStrings(resp.Missing)
	return resp, nil
}
