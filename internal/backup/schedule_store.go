package backup

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/statefile"
)

const (
	scheduleConfigFile    = "config.json"
	scheduleStateFile     = "state.json"
	scheduleSchemaVersion = 1
	scheduleMaxRuns       = 20
)

// ScheduleStore serializes configuration, deadline and history updates for
// one daemon. The scheduler and manual runs share this store.
type ScheduleStore struct {
	dir string
	mu  sync.Mutex
}

func NewScheduleStore(dir string) *ScheduleStore {
	return &ScheduleStore{dir: dir}
}

// ScheduleStorageError keeps filesystem details out of API errors. The
// underlying cause is available to the daemon for logging.
type ScheduleStorageError struct {
	message string
	cause   error
}

func (e *ScheduleStorageError) Error() string { return e.message }
func (e *ScheduleStorageError) Unwrap() error { return e.cause }

// scheduleState is the state.json document.
type scheduleState struct {
	SchemaVersion       int                        `json:"schemaVersion"`
	NextRunAt           string                     `json:"nextRunAt,omitempty"`
	LastRunAt           string                     `json:"lastRunAt,omitempty"`
	LastRunTrigger      string                     `json:"lastRunTrigger,omitempty"`
	LastRunStatus       string                     `json:"lastRunStatus,omitempty"`
	LastSuccessAt       string                     `json:"lastSuccessAt,omitempty"`
	LastFailureAt       string                     `json:"lastFailureAt,omitempty"`
	LastFailureCode     string                     `json:"lastFailureCode,omitempty"`
	LastFailureReason   string                     `json:"lastFailureReason,omitempty"`
	LastVerification    string                     `json:"lastVerification,omitempty"`
	LastArtifact        string                     `json:"lastArtifact,omitempty"`
	LastArtifactBytes   int64                      `json:"lastArtifactBytes,omitempty"`
	LastDurationMs      int64                      `json:"lastDurationMs,omitempty"`
	LastPruned          int                        `json:"lastPruned,omitempty"`
	ConsecutiveFailures int                        `json:"consecutiveFailures"`
	Runs                []client.BackupScheduleRun `json:"runs,omitempty"`
}

func (s *ScheduleStore) ensureDir() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(s.dir, 0o700)
}

func (s *ScheduleStore) write(name string, v any) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	return statefile.WriteJSON(filepath.Join(s.dir, name), v)
}

// Config returns the validated config, or disabled defaults when absent.
// Atomic replacement allows this single-file read outside the update lock.
func (s *ScheduleStore) Config() (client.BackupScheduleConfig, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, scheduleConfigFile))
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultScheduleConfig(), nil
		}
		return client.BackupScheduleConfig{}, fmt.Errorf("read config: %w", err)
	}
	var cfg client.BackupScheduleConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return client.BackupScheduleConfig{}, fmt.Errorf("decode config: %w", err)
	}
	if err := ValidateScheduleConfig(cfg); err != nil {
		return client.BackupScheduleConfig{}, err
	}
	return cfg, nil
}

// The run history is recoverable. Bad configuration fails closed, while
// corrupt or unsupported observations are logged and treated as empty.
func (s *ScheduleStore) state() scheduleState {
	b, err := os.ReadFile(filepath.Join(s.dir, scheduleStateFile))
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("backup schedule state: read: %v", err)
		}
		return scheduleState{SchemaVersion: scheduleSchemaVersion}
	}
	var st scheduleState
	if err := json.Unmarshal(b, &st); err != nil {
		log.Printf("backup schedule state: decode: %v", err)
		return scheduleState{SchemaVersion: scheduleSchemaVersion}
	}
	if st.SchemaVersion != 0 && st.SchemaVersion != scheduleSchemaVersion {
		log.Printf("backup schedule state: unsupported schemaVersion %d; resetting observation state", st.SchemaVersion)
		return scheduleState{SchemaVersion: scheduleSchemaVersion}
	}
	st.SchemaVersion = scheduleSchemaVersion
	return st
}

// Configure preserves a valid deadline when only retention or verification
// changes. A newly enabled schedule starts one interval from now.
func (s *ScheduleStore) Configure(cfg client.BackupScheduleConfig, now time.Time) error {
	if err := ValidateScheduleConfig(cfg); err != nil {
		return fmt.Errorf("invalid backup schedule: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, oldErr := s.Config()
	st := s.state()
	if err := s.write(scheduleConfigFile, cfg); err != nil {
		return &ScheduleStorageError{"failed to persist backup schedule configuration", err}
	}
	_, parseErr := time.Parse(time.RFC3339Nano, st.NextRunAt)
	switch {
	case !cfg.Enabled:
		st.NextRunAt = ""
	case oldErr != nil || !old.Enabled || old.Interval != cfg.Interval || parseErr != nil:
		interval, _, _ := ScheduleConfigDurations(cfg)
		st.NextRunAt = now.UTC().Add(interval).Format(time.RFC3339Nano)
	}
	if err := s.write(scheduleStateFile, st); err != nil {
		return &ScheduleStorageError{"failed to persist backup schedule state", err}
	}
	return nil
}

// NextRun reads the configuration and deadline together. A zero time means
// scheduling is disabled. Persist the initial deadline so restarts keep it.
func (s *ScheduleStore) NextRun(now time.Time) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.Config()
	if err != nil || !cfg.Enabled {
		return time.Time{}, err
	}
	st := s.state()
	if next, err := time.Parse(time.RFC3339Nano, st.NextRunAt); err == nil {
		return next.UTC(), nil
	}
	last, err := time.Parse(time.RFC3339Nano, st.LastRunAt)
	if err != nil {
		last = now
	}
	interval, _, _ := ScheduleConfigDurations(cfg)
	next := last.UTC().Add(interval)
	st.NextRunAt = next.Format(time.RFC3339Nano)
	if err := s.write(scheduleStateFile, st); err != nil {
		log.Printf("backup schedule state: persist next run: %v", err)
	}
	return next, nil
}

// RecordRun uses the configuration in effect at completion, including
// changes made while the archive was being written or verified.
func (s *ScheduleStore) RecordRun(run client.BackupScheduleRun, success bool, finished time.Time) (client.BackupScheduleRunResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state()
	st.LastRunAt = run.FinishedAt
	st.LastRunTrigger = run.Trigger
	st.LastRunStatus = run.Status
	st.LastDurationMs = run.DurationMS
	st.LastPruned = run.Pruned
	st.LastVerification = run.Verification
	if success {
		st.LastSuccessAt = run.FinishedAt
		st.LastArtifact = run.Artifact
		st.LastArtifactBytes = run.ArtifactBytes
		st.ConsecutiveFailures = 0
	} else {
		st.ConsecutiveFailures++
		st.LastFailureAt = run.FinishedAt
		st.LastFailureCode = run.FailureCode
		st.LastFailureReason = run.Error
	}
	st.Runs = append(st.Runs, run)
	if len(st.Runs) > scheduleMaxRuns {
		st.Runs = append([]client.BackupScheduleRun(nil), st.Runs[len(st.Runs)-scheduleMaxRuns:]...)
	}

	st.NextRunAt = ""
	if cfg, err := s.Config(); err == nil && cfg.Enabled {
		interval, _, _ := ScheduleConfigDurations(cfg)
		st.NextRunAt = finished.UTC().Add(interval).Format(time.RFC3339Nano)
	}
	err := s.write(scheduleStateFile, st)
	return client.BackupScheduleRunResult{
		SchemaVersion:       scheduleSchemaVersion,
		StartedAt:           run.StartedAt,
		FinishedAt:          run.FinishedAt,
		Trigger:             run.Trigger,
		Status:              run.Status,
		Verification:        run.Verification,
		Artifact:            run.Artifact,
		ArtifactBytes:       run.ArtifactBytes,
		Pruned:              run.Pruned,
		DurationMS:          run.DurationMS,
		FailureCode:         run.FailureCode,
		Error:               run.Error,
		ConsecutiveFailures: st.ConsecutiveFailures,
		NextRunAt:           st.NextRunAt,
	}, err
}
