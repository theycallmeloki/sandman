package main

// Automated backup schedules: strict configuration, durable schedule/run
// state, idempotent startup rescheduling, verification of every produced
// archive, bounded artifact retention, and failure alert/status reporting.
//
// State layout under <state>/backups/ (declared by the state ownership
// registry as RootBackups):
//   - config.json: validated schedule configuration (0700 dir, 0600 file)
//   - state.json:  durable schedule/run status and bounded run history
//   - sandman-backup-<timestamp>.tar.gz: retained scheduled archives
//
// Config and state are atomically rewritten. Scheduled archives are written
// to an excluded temp file, verified through internal/backup.Verify, and
// only then renamed into place and recorded as the latest successful backup.
// Status surfaces never expose host-private paths or secret values; run
// records carry basename-only artifact names and fixed/sanitized failure
// reasons.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/stateinventory"
)

const (
	backupScheduleConfigFileName = "config.json"
	backupScheduleStateFileName  = "state.json"
	backupScheduleSchemaVersion  = 1
	backupScheduleMaxRuns        = 20

	backupRunTriggerScheduled = "scheduled"
	backupRunTriggerManual    = "manual"

	backupRunStatusSuccess = "success"
	backupRunStatusFailed  = "failed"

	backupVerifyPassed   = "passed"
	backupVerifyFailed   = "failed"
	backupVerifyDisabled = "disabled"
	backupVerifyNotRun   = "not_run"

	backupFailConfigInvalid  = "config_invalid"
	backupFailWrite          = "backup_write_failed"
	backupFailVerification   = "verification_failed"
	backupFailPublish        = "backup_publish_failed"
	backupFailReasonConfig   = "backup schedule configuration is invalid"
	backupFailReasonWrite    = "failed to write backup archive"
	backupFailReasonPublish  = "failed to publish backup archive"
	backupFailReasonVerify   = "backup archive verification failed"
	backupScheduleAlertCode  = "backup_schedule"
	backupScheduleAlertTitle = "Scheduled backup failed"
	backupScheduleOwner      = "data-on-call"
	backupScheduleRunbook    = "docs/operations/backup.md#alerts"
)

// errBackupScheduleBusy is returned by run-now and a scheduled tick when a
// backup run is already executing in this daemon. The API maps it to 409.
var errBackupScheduleBusy = errors.New("backup already in progress")

// backupScheduleDurableState is the state.json document.
type backupScheduleDurableState struct {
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

type backupScheduleHooks struct {
	// runStarted runs after the single-run guard is acquired and before the
	// archive is written (tests use it to hold a run for concurrency checks).
	runStarted func()
	// beforeVerify receives the temp archive path before verification and
	// rename (tests use it to corrupt the archive deterministically).
	beforeVerify func(path string)
}

// backupSchedulerState is per-daemon scheduler runtime state (loop lifecycle,
// single-run guard, and test seams). It is kept in this file's registry so
// the shared daemon/runtime_state definitions need not change, matching the
// opsState pattern.
type backupSchedulerState struct {
	mu      sync.Mutex
	stateMu sync.Mutex // serializes config/state read-modify-write
	started bool
	stop    chan struct{}
	wake    chan struct{}
	done    chan struct{}
	runMu   sync.Mutex
	running atomic.Bool
	hooks   backupScheduleHooks
}

var backupSchedulerStates sync.Map // *daemon -> *backupSchedulerState

func (d *daemon) backupScheduler() *backupSchedulerState {
	if s, ok := backupSchedulerStates.Load(d); ok {
		return s.(*backupSchedulerState)
	}
	s, _ := backupSchedulerStates.LoadOrStore(d, &backupSchedulerState{})
	return s.(*backupSchedulerState)
}

func (d *daemon) setBackupScheduleHooks(h backupScheduleHooks) {
	s := d.backupScheduler()
	s.mu.Lock()
	s.hooks = h
	s.mu.Unlock()
}

func (d *daemon) readBackupScheduleHooks() backupScheduleHooks {
	s := d.backupScheduler()
	s.mu.Lock()
	h := s.hooks
	s.mu.Unlock()
	return h
}

func (d *daemon) backupScheduleDir() string {
	return filepath.Join(d.state, stateinventory.RootBackups)
}

func (d *daemon) backupScheduleConfigPath() string {
	return filepath.Join(d.backupScheduleDir(), backupScheduleConfigFileName)
}

func (d *daemon) backupScheduleStatePath() string {
	return filepath.Join(d.backupScheduleDir(), backupScheduleStateFileName)
}

func (d *daemon) ensureBackupScheduleDir() error {
	dir := d.backupScheduleDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	return nil
}

// writeBackupScheduleData atomically replaces path with data (0600 file).
func (d *daemon) writeBackupScheduleData(path string, data []byte) error {
	if err := d.ensureBackupScheduleDir(); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (d *daemon) readBackupScheduleConfig() (client.BackupScheduleConfig, bool, error) {
	b, err := os.ReadFile(d.backupScheduleConfigPath())
	if err != nil {
		if os.IsNotExist(err) {
			return backup.DefaultScheduleConfig(), false, nil
		}
		return client.BackupScheduleConfig{}, false, fmt.Errorf("read config: %w", err)
	}
	var cfg client.BackupScheduleConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return client.BackupScheduleConfig{}, false, fmt.Errorf("decode config: %w", err)
	}
	if err := backup.ValidateScheduleConfig(cfg); err != nil {
		return client.BackupScheduleConfig{}, false, err
	}
	return cfg, true, nil
}

func newBackupScheduleDurableState() backupScheduleDurableState {
	return backupScheduleDurableState{SchemaVersion: backupScheduleSchemaVersion}
}

// readBackupScheduleState reads state.json. Run/observation state is
// recoverable: a corrupt or unknown-version file is logged and treated as
// empty rather than preventing backup scheduling or status reporting.
func (d *daemon) readBackupScheduleState() backupScheduleDurableState {
	b, err := os.ReadFile(d.backupScheduleStatePath())
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("backup schedule state: read: %v", err)
		}
		return newBackupScheduleDurableState()
	}
	var st backupScheduleDurableState
	if err := json.Unmarshal(b, &st); err != nil {
		log.Printf("backup schedule state: decode: %v", err)
		return newBackupScheduleDurableState()
	}
	if st.SchemaVersion != 0 && st.SchemaVersion != backupScheduleSchemaVersion {
		log.Printf("backup schedule state: unsupported schemaVersion %d; resetting observation state", st.SchemaVersion)
		return newBackupScheduleDurableState()
	}
	st.SchemaVersion = backupScheduleSchemaVersion
	return st
}

func (d *daemon) writeBackupScheduleStateLocked(st backupScheduleDurableState) error {
	st.SchemaVersion = backupScheduleSchemaVersion
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return d.writeBackupScheduleData(d.backupScheduleStatePath(), b)
}

func parseBackupScheduleTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

// sanitizeBackupScheduleText removes host-private state paths from status
// text. Backup verification errors only name archive entries; OS errors are
// never copied into status (fixed messages are used instead).
func (d *daemon) sanitizeBackupScheduleText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if d.state != "" {
		s = strings.ReplaceAll(s, d.state, "<state>")
	}
	return s
}

// ---- scheduler loop ----

// startBackupScheduler starts the daemon's single backup scheduler loop if
// the persisted configuration is enabled. Calling it repeatedly is
// idempotent: an existing loop is only woken to reload configuration/state,
// never duplicated.
func (d *daemon) startBackupScheduler() {
	cfg, _, err := d.readBackupScheduleConfig()
	if err != nil {
		log.Printf("sandman: backup schedule: %v", err)
		return
	}
	if !cfg.Enabled {
		return
	}
	s := d.backupScheduler()
	s.mu.Lock()
	if s.started {
		if s.wake != nil {
			select {
			case s.wake <- struct{}{}:
			default:
			}
		}
		s.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	s.started = true
	s.stop = stop
	s.wake = wake
	s.done = done
	s.mu.Unlock()
	go guard(func() {
		defer close(done)
		d.backupSchedulerLoop(stop, wake)
	})
}

func (d *daemon) wakeBackupScheduler() {
	s := d.backupScheduler()
	s.mu.Lock()
	if s.started && s.wake != nil {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	s.mu.Unlock()
}

// stopBackupScheduler stops this daemon's scheduler loop and waits for it to
// exit. Used by tests and graceful teardown.
func (d *daemon) stopBackupScheduler() {
	s := d.backupScheduler()
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	stop := s.stop
	done := s.done
	s.started = false
	s.stop = nil
	s.wake = nil
	s.done = nil
	close(stop)
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (d *daemon) backupSchedulerLoop(stop, wake <-chan struct{}) {
	for {
		cfg, _, err := d.readBackupScheduleConfig()
		if err != nil {
			log.Printf("sandman: backup schedule: %v", err)
			select {
			case <-stop:
				return
			case <-wake:
				continue
			}
		}
		if !cfg.Enabled {
			select {
			case <-stop:
				return
			case <-wake:
				continue
			}
		}
		next, err := d.backupScheduleNextRunTime(cfg, time.Now().UTC())
		if err != nil {
			log.Printf("sandman: backup schedule: %v", err)
			select {
			case <-stop:
				return
			case <-wake:
				continue
			}
		}
		wait := time.Until(next)
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		select {
		case <-stop:
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
			continue
		case <-timer.C:
		}
		// Re-check configuration/due time: a config update may have raced
		// the timer tick.
		cfg, _, err = d.readBackupScheduleConfig()
		if err != nil || !cfg.Enabled {
			continue
		}
		next, err = d.backupScheduleNextRunTime(cfg, time.Now().UTC())
		if err != nil {
			continue
		}
		if time.Now().UTC().Before(next) {
			continue
		}
		if _, err := d.runBackupSchedule(backupRunTriggerScheduled); errors.Is(err, errBackupScheduleBusy) {
			// A manual run holds the single-run guard; its completion wakes
			// the loop so the schedule is recomputed without overlap.
			select {
			case <-stop:
				return
			case <-wake:
				continue
			}
		}
	}
}

// backupScheduleNextRunTime returns the durable next-run time, initializing
// it from the last run (or now + interval) when absent and persisting the
// initialization so restart before the first run does not drift.
func (d *daemon) backupScheduleNextRunTime(cfg client.BackupScheduleConfig, now time.Time) (time.Time, error) {
	interval, _, err := backup.ScheduleConfigDurations(cfg)
	if err != nil {
		return time.Time{}, err
	}
	s := d.backupScheduler()
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	st := d.readBackupScheduleState()
	if t, ok := parseBackupScheduleTime(st.NextRunAt); ok {
		return t, nil
	}
	var next time.Time
	if t, ok := parseBackupScheduleTime(st.LastRunAt); ok {
		next = t.Add(interval)
	} else {
		next = now.Add(interval)
	}
	st.NextRunAt = next.UTC().Format(time.RFC3339Nano)
	if err := d.writeBackupScheduleStateLocked(st); err != nil {
		log.Printf("backup schedule state: persist next run: %v", err)
	}
	return next, nil
}

// ---- configuration ----

// saveBackupScheduleConfig validates and persists cfg, updates NextRunAt
// idempotently, and wakes/starts the scheduler when enabled.
func (d *daemon) saveBackupScheduleConfig(cfg client.BackupScheduleConfig, now time.Time) (client.BackupScheduleStatus, error) {
	if err := backup.ValidateScheduleConfig(cfg); err != nil {
		return client.BackupScheduleStatus{}, fmt.Errorf("invalid backup schedule: %w", err)
	}
	interval, _, err := backup.ScheduleConfigDurations(cfg)
	if err != nil {
		return client.BackupScheduleStatus{}, fmt.Errorf("invalid backup schedule: %w", err)
	}
	s := d.backupScheduler()
	s.stateMu.Lock()
	oldCfg, oldExists, oldErr := d.readBackupScheduleConfig()
	st := d.readBackupScheduleState()
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		s.stateMu.Unlock()
		return client.BackupScheduleStatus{}, internal("failed to encode backup schedule configuration")
	}
	if err := d.writeBackupScheduleData(d.backupScheduleConfigPath(), b); err != nil {
		s.stateMu.Unlock()
		log.Printf("backup schedule config: write: %v", err)
		return client.BackupScheduleStatus{}, internal("failed to persist backup schedule configuration")
	}
	if cfg.Enabled {
		keepNext := oldErr == nil && oldExists && oldCfg.Enabled && oldCfg.Interval == cfg.Interval
		if !keepNext {
			st.NextRunAt = now.UTC().Add(interval).Format(time.RFC3339Nano)
		} else if _, ok := parseBackupScheduleTime(st.NextRunAt); !ok {
			st.NextRunAt = now.UTC().Add(interval).Format(time.RFC3339Nano)
		}
	} else {
		st.NextRunAt = ""
	}
	if err := d.writeBackupScheduleStateLocked(st); err != nil {
		s.stateMu.Unlock()
		log.Printf("backup schedule state: write: %v", err)
		return client.BackupScheduleStatus{}, internal("failed to persist backup schedule state")
	}
	s.stateMu.Unlock()

	if cfg.Enabled {
		d.startBackupScheduler()
	} else {
		d.wakeBackupScheduler()
	}
	return d.backupScheduleStatus(now)
}

// ---- status ----

func (d *daemon) listBackupScheduleArtifacts() ([]client.BackupScheduleArtifact, error) {
	dir := d.backupScheduleDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []client.BackupScheduleArtifact{}, nil
		}
		return nil, err
	}
	type artifactInfo struct {
		client.BackupScheduleArtifact
		mod time.Time
	}
	infos := make([]artifactInfo, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !backup.IsScheduleArtifactName(name) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		infos = append(infos, artifactInfo{
			BackupScheduleArtifact: client.BackupScheduleArtifact{
				Name:       name,
				Bytes:      info.Size(),
				ModifiedAt: info.ModTime().UTC().Format(time.RFC3339Nano),
			},
			mod: info.ModTime().UTC(),
		})
	}
	sort.Slice(infos, func(i, j int) bool {
		if !infos[i].mod.Equal(infos[j].mod) {
			return infos[i].mod.After(infos[j].mod)
		}
		return infos[i].Name > infos[j].Name
	})
	out := make([]client.BackupScheduleArtifact, 0, len(infos))
	for _, info := range infos {
		out = append(out, info.BackupScheduleArtifact)
	}
	return out, nil
}

func backupScheduleAlert(cfg client.BackupScheduleConfig, st backupScheduleDurableState) client.BackupScheduleAlert {
	alert := client.BackupScheduleAlert{
		Code:     backupScheduleAlertCode,
		Title:    backupScheduleAlertTitle,
		Status:   client.AlertStatusHealthy,
		Severity: client.AlertSeverityInfo,
		Owner:    backupScheduleOwner,
		Runbook:  backupScheduleRunbook,
	}
	switch {
	case st.ConsecutiveFailures >= 2:
		alert.Status = client.AlertStatusCritical
		alert.Severity = client.AlertSeverityCritical
		code := st.LastFailureCode
		if code == "" {
			code = "unknown"
		}
		alert.Reason = fmt.Sprintf("backup schedule failed %d consecutive times (%s)", st.ConsecutiveFailures, code)
	case st.ConsecutiveFailures == 1:
		alert.Status = client.AlertStatusWarning
		alert.Severity = client.AlertSeverityWarning
		code := st.LastFailureCode
		if code == "" {
			code = "unknown"
		}
		alert.Reason = fmt.Sprintf("backup schedule run failed (%s)", code)
	case !cfg.Enabled:
		alert.Reason = "backup schedule is disabled"
	case st.LastRunStatus == "":
		alert.Status = client.AlertStatusUnknown
		alert.Reason = "backup schedule enabled; no run recorded yet"
	default:
		alert.Reason = "last backup run succeeded"
	}
	return alert
}

func (d *daemon) backupScheduleStatus(now time.Time) (client.BackupScheduleStatus, error) {
	cfg, _, err := d.readBackupScheduleConfig()
	if err != nil {
		log.Printf("sandman: backup schedule: %v", err)
		return client.BackupScheduleStatus{}, internal("backup schedule configuration is corrupt or unreadable")
	}
	st := d.readBackupScheduleState()
	artifacts, err := d.listBackupScheduleArtifacts()
	if err != nil {
		log.Printf("backup schedule artifacts: %v", err)
		return client.BackupScheduleStatus{}, internal("backup schedule artifacts are unreadable")
	}
	runs := st.Runs
	if runs == nil {
		runs = []client.BackupScheduleRun{}
	}
	s := d.backupScheduler()
	return client.BackupScheduleStatus{
		SchemaVersion:       backupScheduleSchemaVersion,
		GeneratedAt:         now.UTC().Format(time.RFC3339Nano),
		Config:              cfg,
		Running:             s.running.Load(),
		NextRunAt:           st.NextRunAt,
		LastRunAt:           st.LastRunAt,
		LastRunTrigger:      st.LastRunTrigger,
		LastRunStatus:       st.LastRunStatus,
		LastSuccessAt:       st.LastSuccessAt,
		LastFailureAt:       st.LastFailureAt,
		LastFailureCode:     st.LastFailureCode,
		LastFailureReason:   st.LastFailureReason,
		LastVerification:    st.LastVerification,
		LastArtifact:        st.LastArtifact,
		LastArtifactBytes:   st.LastArtifactBytes,
		LastDurationMs:      st.LastDurationMs,
		LastPruned:          st.LastPruned,
		ConsecutiveFailures: st.ConsecutiveFailures,
		Runs:                runs,
		Artifacts:           artifacts,
		Alert:               backupScheduleAlert(cfg, st),
	}, nil
}

// ---- artifact retention ----

// pruneBackupScheduleArtifacts enforces count/age/byte retention over
// scheduler-named artifacts only. The just-produced artifact is never
// deleted, and non-matching config/state/operator files are never touched.
func (d *daemon) pruneBackupScheduleArtifacts(cfg client.BackupScheduleConfig, now time.Time, protect string) int {
	dir := d.backupScheduleDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("backup schedule retention: read dir: %v", err)
		}
		return 0
	}
	arts := make([]backup.ScheduleArtifact, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !backup.IsScheduleArtifactName(name) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		arts = append(arts, backup.ScheduleArtifact{Name: name, Size: info.Size(), ModTime: info.ModTime().UTC()})
	}
	expired, err := backup.SelectExpiredScheduleArtifacts(arts, now.UTC(), cfg)
	if err != nil {
		log.Printf("backup schedule retention: %v", err)
		return 0
	}
	removed := 0
	for _, a := range expired {
		if a.Name == protect {
			continue // never delete the artifact produced by this run
		}
		if err := os.Remove(filepath.Join(dir, a.Name)); err != nil {
			if !os.IsNotExist(err) {
				log.Printf("backup schedule retention: remove %s: %v", a.Name, err)
			}
			continue
		}
		removed++
	}
	return removed
}

// ---- run execution ----

func (d *daemon) nextBackupScheduleArtifactName(dir string, now time.Time) string {
	base := fmt.Sprintf("%s%s%s", backup.ScheduleArtifactPrefix, now.UTC().Format("20060102T150405.000000000Z"), backup.ScheduleArtifactSuffix)
	name := base
	stem := strings.TrimSuffix(base, backup.ScheduleArtifactSuffix)
	for i := 1; ; i++ {
		if _, err := os.Lstat(filepath.Join(dir, name)); os.IsNotExist(err) {
			return name
		}
		name = stem + "-" + strconv.Itoa(i) + backup.ScheduleArtifactSuffix
	}
}

// runBackupSchedule executes one backup run under the single-run guard.
// Execution failures are represented in the returned result (HTTP 200 for
// run-now); err is reserved for a concurrent-run rejection.
func (d *daemon) runBackupSchedule(trigger string) (client.BackupScheduleRunResult, error) {
	s := d.backupScheduler()
	if !s.runMu.TryLock() {
		return client.BackupScheduleRunResult{}, errBackupScheduleBusy
	}
	defer s.runMu.Unlock()
	s.running.Store(true)
	defer s.running.Store(false)

	started := time.Now().UTC()
	hooks := d.readBackupScheduleHooks()
	if hooks.runStarted != nil {
		hooks.runStarted()
	}

	fail := func(code, reason, verification string) client.BackupScheduleRunResult {
		finished := time.Now().UTC()
		run := client.BackupScheduleRun{
			StartedAt:    started.Format(time.RFC3339Nano),
			FinishedAt:   finished.Format(time.RFC3339Nano),
			Trigger:      trigger,
			Status:       backupRunStatusFailed,
			Verification: verification,
			DurationMS:   finished.Sub(started).Milliseconds(),
			FailureCode:  code,
			Error:        reason,
		}
		return d.completeBackupScheduleRun(run, false, finished)
	}

	cfg, _, err := d.readBackupScheduleConfig()
	if err != nil {
		log.Printf("backup schedule run: config: %v", err)
		return fail(backupFailConfigInvalid, backupFailReasonConfig, backupVerifyNotRun), nil
	}
	if err := d.ensureBackupScheduleDir(); err != nil {
		log.Printf("backup schedule run: state dir: %v", err)
		return fail(backupFailWrite, backupFailReasonWrite, backupVerifyNotRun), nil
	}
	dir := d.backupScheduleDir()
	tmp, err := os.CreateTemp(dir, ".tmp-backup-*")
	if err != nil {
		log.Printf("backup schedule run: create temp archive: %v", err)
		return fail(backupFailWrite, backupFailReasonWrite, backupVerifyNotRun), nil
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		log.Printf("backup schedule run: chmod temp archive: %v", err)
		return fail(backupFailWrite, backupFailReasonWrite, backupVerifyNotRun), nil
	}
	if err := d.writeBackupArchive(tmp); err != nil {
		_ = tmp.Close()
		log.Printf("backup schedule run: write archive: %v", err)
		return fail(backupFailWrite, backupFailReasonWrite, backupVerifyNotRun), nil
	}
	if err := tmp.Close(); err != nil {
		log.Printf("backup schedule run: close archive: %v", err)
		return fail(backupFailWrite, backupFailReasonWrite, backupVerifyNotRun), nil
	}

	if hooks.beforeVerify != nil {
		hooks.beforeVerify(tmpPath)
	}

	verification := backupVerifyDisabled
	if cfg.Verify {
		f, err := os.Open(tmpPath)
		if err != nil {
			log.Printf("backup schedule run: open archive for verify: %v", err)
			return fail(backupFailVerification, backupFailReasonVerify, backupVerifyFailed), nil
		}
		_, verifyErr := backup.Verify(f)
		_ = f.Close()
		if verifyErr != nil {
			reason := d.sanitizeBackupScheduleText(verifyErr.Error())
			if reason == "" {
				reason = backupFailReasonVerify
			}
			log.Printf("backup schedule run: verification failed: %s", reason)
			return fail(backupFailVerification, reason, backupVerifyFailed), nil
		}
		verification = backupVerifyPassed
	}

	finished := time.Now().UTC()
	name := d.nextBackupScheduleArtifactName(dir, finished)
	finalPath := filepath.Join(dir, name)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		log.Printf("backup schedule run: publish archive: %v", err)
		return fail(backupFailPublish, backupFailReasonPublish, verification), nil
	}
	cleanup = false
	_ = os.Chmod(finalPath, 0o600)
	var artifactBytes int64
	if info, err := os.Stat(finalPath); err == nil {
		artifactBytes = info.Size()
	}

	pruned := d.pruneBackupScheduleArtifacts(cfg, finished, name)
	// Record the health success timestamp only after verification and
	// atomic publication succeeded (or verification was explicitly disabled).
	d.recordBackupSuccess(finished.Format(time.RFC3339Nano))

	run := client.BackupScheduleRun{
		StartedAt:     started.Format(time.RFC3339Nano),
		FinishedAt:    finished.Format(time.RFC3339Nano),
		Trigger:       trigger,
		Status:        backupRunStatusSuccess,
		Verification:  verification,
		Artifact:      name,
		ArtifactBytes: artifactBytes,
		Pruned:        pruned,
		DurationMS:    finished.Sub(started).Milliseconds(),
	}
	return d.completeBackupScheduleRun(run, true, finished), nil
}

// completeBackupScheduleRun updates and persists durable schedule/run state,
// audits non-HTTP (scheduled) runs, and wakes the scheduler loop.
func (d *daemon) completeBackupScheduleRun(run client.BackupScheduleRun, success bool, finished time.Time) client.BackupScheduleRunResult {
	s := d.backupScheduler()
	s.stateMu.Lock()
	st := d.readBackupScheduleState()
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
	if len(st.Runs) > backupScheduleMaxRuns {
		st.Runs = append([]client.BackupScheduleRun(nil), st.Runs[len(st.Runs)-backupScheduleMaxRuns:]...)
	}
	// Re-read configuration at completion so a concurrent config update is
	// respected when computing the next scheduled run.
	cfg, _, cfgErr := d.readBackupScheduleConfig()
	if cfgErr == nil && cfg.Enabled {
		if interval, _, err := backup.ScheduleConfigDurations(cfg); err == nil {
			st.NextRunAt = finished.UTC().Add(interval).Format(time.RFC3339Nano)
		}
	} else {
		st.NextRunAt = ""
	}
	if err := d.writeBackupScheduleStateLocked(st); err != nil {
		log.Printf("backup schedule state: persist run: %v", err)
	}
	nextRunAt := st.NextRunAt
	failures := st.ConsecutiveFailures
	s.stateMu.Unlock()

	evType := "backup.success"
	if !success {
		evType = "backup.failure"
	}
	_, _ = d.emitNotificationEvent(client.NotificationEvent{
		ID: "backup:" + run.StartedAt + ":" + run.Status, Type: evType, State: run.Status, Reason: run.Error,
		Fields: map[string]string{
			"trigger": run.Trigger, "artifact": run.Artifact, "verification": run.Verification,
			"failureCode": run.FailureCode, "consecutiveFailures": strconv.Itoa(failures),
		},
	})
	d.emitBackupEvent(run.Status, run.StartedAt, run.Artifact, run.Error, run.Trigger,
		run.Verification, run.FailureCode, run.DurationMS)

	if run.Trigger != backupRunTriggerManual {
		d.recordBackupScheduleAudit(run, finished)
	}
	d.wakeBackupScheduler()

	return client.BackupScheduleRunResult{
		SchemaVersion:       backupScheduleSchemaVersion,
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
		ConsecutiveFailures: failures,
		NextRunAt:           nextRunAt,
	}
}

// recordBackupScheduleAudit appends the value-free mutation audit record for
// a scheduler-initiated run. Manual runs are audited once by the HTTP audit
// wrapper, so only non-manual triggers are recorded here.
func (d *daemon) recordBackupScheduleAudit(run client.BackupScheduleRun, finished time.Time) {
	req, err := http.NewRequest(http.MethodPost, "/api/v1/backup/schedule/run", nil)
	if err != nil {
		return
	}
	req.RemoteAddr = "scheduler"
	status := http.StatusOK
	if run.Status != backupRunStatusSuccess {
		status = http.StatusInternalServerError
	}
	dur := finished.Sub(parseBackupScheduleTimeOrZero(run.StartedAt))
	if dur < 0 {
		dur = 0
	}
	d.recordMutation("backup.schedule.run", req, status, dur)
}

func parseBackupScheduleTimeOrZero(s string) time.Time {
	if t, ok := parseBackupScheduleTime(s); ok {
		return t
	}
	return time.Time{}
}

// ---- HTTP handlers ----

// decodeStrictBackupScheduleConfig rejects unknown fields and trailing data
// so misspelled schedule options cannot silently fall back to defaults.
func decodeStrictBackupScheduleConfig(r io.Reader, v any) error {
	dec := json.NewDecoder(io.LimitReader(r, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("empty request body")
		}
		return fmt.Errorf("invalid request body")
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("invalid request body")
	}
	return nil
}

func (d *daemon) backupScheduleGetH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.backupScheduleStatus(time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) backupScheduleStatusH(w http.ResponseWriter, r *http.Request) error {
	return d.backupScheduleGetH(w, r)
}

func (d *daemon) backupScheduleSetH(w http.ResponseWriter, r *http.Request) error {
	defer r.Body.Close()
	var cfg client.BackupScheduleConfig
	if err := decodeStrictBackupScheduleConfig(r.Body, &cfg); err != nil {
		return err
	}
	if err := backup.ValidateScheduleConfig(cfg); err != nil {
		return fmt.Errorf("invalid backup schedule: %w", err)
	}
	st, err := d.saveBackupScheduleConfig(cfg, time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) backupScheduleRunH(w http.ResponseWriter, r *http.Request) error {
	res, err := d.runBackupSchedule(backupRunTriggerManual)
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}
