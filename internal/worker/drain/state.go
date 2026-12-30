// Package drain handles worker drain policy, state persistence, and status
// projections. The host registry serializes updates and enforces placement.
package drain

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

const (
	FileName      = "worker-drains.json"
	SchemaVersion = 1
)

// State is one persisted drain mark. The presence of an entry means
// the host is administratively drained until an explicit undrain.
type State struct {
	Host          string   `json:"host"`
	DrainedAt     string   `json:"drainedAt"`
	Reason        string   `json:"reason,omitempty"`
	Timeout       string   `json:"timeout,omitempty"` // canonical Go duration; empty means no timeout
	Deadline      string   `json:"deadline,omitempty"`
	CancelPolicy  string   `json:"cancelPolicy"` // wait | cancel
	CancelledAt   string   `json:"cancelledAt,omitempty"`
	CancelledJobs []string `json:"cancelledJobs,omitempty"`
}

type File struct {
	SchemaVersion int     `json:"schemaVersion"`
	Drains        []State `json:"drains"`
}

func (st *State) Clone() *State {
	if st == nil {
		return nil
	}
	cp := *st
	cp.CancelledJobs = append([]string(nil), st.CancelledJobs...)
	return &cp
}

// Load treats a missing file as an empty set. Older files may lack a schema
// or policy, and unknown policies default to waiting for the job to finish.
func Load(path string) (map[string]*State, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]*State{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("worker drain state: read %s: %w", path, err)
	}
	var file File
	if err := json.Unmarshal(b, &file); err != nil {
		return nil, fmt.Errorf("worker drain state: decode %s: %w", path, err)
	}
	if file.SchemaVersion != 0 && file.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("worker drain state: unsupported schemaVersion %d in %s", file.SchemaVersion, path)
	}
	loaded := make(map[string]*State, len(file.Drains))
	for _, st := range file.Drains {
		if strings.TrimSpace(st.Host) == "" || len(st.Host) > maxNameLen {
			continue
		}
		if st.CancelPolicy != client.WorkerDrainPolicyCancel {
			st.CancelPolicy = client.WorkerDrainPolicyWait
		}
		if st.Deadline != "" {
			if _, err := time.Parse(time.RFC3339Nano, st.Deadline); err != nil {
				st.Deadline = ""
			}
		}
		sort.Strings(st.CancelledJobs)
		loaded[st.Host] = &st
	}
	return loaded, nil
}

// Update stages a complete snapshot, publishes it by rename, then updates the
// live map. The caller holds the registry lock and mirrors committed changes
// to registered workers. An empty path selects in-memory state.
func Update(path string, states map[string]*State, name string, change func(*State) (*State, bool)) (prev, next *State, changed bool, err error) {
	prev = states[name].Clone()
	next, changed = change(prev.Clone())
	if !changed {
		return prev, prev, false, nil
	}
	if next != nil {
		next.Host = name
	}
	if path != "" {
		snapshot := make([]State, 0, len(states)+1)
		for n, st := range states {
			if n != name && st != nil {
				snapshot = append(snapshot, *st)
			}
		}
		if next != nil {
			snapshot = append(snapshot, *next)
		}
		sort.Slice(snapshot, func(i, j int) bool { return snapshot[i].Host < snapshot[j].Host })
		if err := write(path, snapshot); err != nil {
			return prev, nil, false, err
		}
	}
	if next == nil {
		delete(states, name)
	} else {
		states[name] = next.Clone()
	}
	return prev, next, true, nil
}

func write(path string, states []State) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("worker drain state: create directory: %w", err)
	}
	b, err := json.MarshalIndent(File{
		SchemaVersion: SchemaVersion,
		Drains:        states,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("worker drain state: encode: %w", err)
	}
	f, err := os.CreateTemp(dir, ".tmp-worker-drains-*")
	if err != nil {
		return fmt.Errorf("worker drain state: create temp: %w", err)
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("worker drain state: write: %w", err)
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("worker drain state: chmod: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("worker drain state: close: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("worker drain state: publish: %w", err)
	}
	return nil
}
