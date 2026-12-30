package main

// The daemon runs one scheduled or manual backup at a time. It captures
// and optionally verifies each archive, then publishes through the schedule
// store before updating health, notifications, event history and audit.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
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
	backupRunTriggerScheduled = "scheduled"
	backupRunTriggerManual    = "manual"

	backupRunStatusSuccess = "success"
	backupRunStatusFailed  = "failed"

	backupVerifyPassed   = "passed"
	backupVerifyFailed   = "failed"
	backupVerifyDisabled = "disabled"
	backupVerifyNotRun   = "not_run"

	backupFailConfigInvalid = "config_invalid"
	backupFailWrite         = "backup_write_failed"
	backupFailVerification  = "verification_failed"
	backupFailPublish       = "backup_publish_failed"
	backupFailReasonConfig  = "backup schedule configuration is invalid"
	backupFailReasonWrite   = "failed to write backup archive"
	backupFailReasonPublish = "failed to publish backup archive"
	backupFailReasonVerify  = "backup archive verification failed"
)

// errBackupScheduleBusy is returned by run-now and a scheduled tick when a
// backup run is already executing in this daemon. The API maps it to 409.
var errBackupScheduleBusy = errors.New("backup already in progress")

type backupScheduleHooks struct {
	// runStarted runs after the single-run guard is acquired and before the
	// archive is written (tests use it to hold a run for concurrency checks).
	runStarted func()
	// beforeVerify receives the temp archive path before verification and
	// rename (tests use it to corrupt the archive deterministically).
	beforeVerify func(path string)
}

// backupSchedulerState is per-daemon scheduler runtime state (loop lifecycle,
// single-run guard, and test seams).
type backupSchedulerState struct {
	mu        sync.Mutex
	storeOnce sync.Once
	store     *backup.ScheduleStore
	started   bool
	stop      chan struct{}
	wake      chan struct{}
	done      chan struct{}
	runMu     sync.Mutex
	running   atomic.Bool
	hooks     backupScheduleHooks
}

func (d *daemon) backupScheduler() *backupSchedulerState { return &d.runtime().backups }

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

func (d *daemon) backupScheduleStore() *backup.ScheduleStore {
	s := d.backupScheduler()
	s.storeOnce.Do(func() {
		s.store = backup.NewScheduleStore(filepath.Join(d.state, stateinventory.RootBackups))
	})
	return s.store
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
	cfg, err := d.backupScheduleStore().Config()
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
	store := d.backupScheduleStore()
	for {
		next, err := store.NextRun(time.Now().UTC())
		if err != nil {
			log.Printf("sandman: backup schedule: %v", err)
		}
		if err != nil || next.IsZero() {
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
		next, err = store.NextRun(time.Now().UTC())
		if err != nil || next.IsZero() || time.Now().UTC().Before(next) {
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

// Keep validation errors visible to callers while logging filesystem
// failures only on the daemon.
func backupScheduleError(err error) error {
	var storage *backup.ScheduleStorageError
	if errors.As(err, &storage) {
		log.Printf("backup schedule: %v: %v", storage, storage.Unwrap())
		return internal("%s", storage.Error())
	}
	return err
}

func (d *daemon) saveBackupScheduleConfig(cfg client.BackupScheduleConfig, now time.Time) (client.BackupScheduleStatus, error) {
	if err := d.backupScheduleStore().Configure(cfg, now); err != nil {
		return client.BackupScheduleStatus{}, backupScheduleError(err)
	}
	if cfg.Enabled {
		d.startBackupScheduler()
	} else {
		d.wakeBackupScheduler()
	}
	return d.backupScheduleStatus(now)
}

func (d *daemon) backupScheduleStatus(now time.Time) (client.BackupScheduleStatus, error) {
	st, err := d.backupScheduleStore().Status(now, d.backupScheduler().running.Load())
	return st, backupScheduleError(err)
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

	store := d.backupScheduleStore()
	cfg, err := store.Config()
	if err != nil {
		log.Printf("backup schedule run: config: %v", err)
		return fail(backupFailConfigInvalid, backupFailReasonConfig, backupVerifyNotRun), nil
	}

	tmp, err := store.CreateArchive()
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
	artifact, pruned, err := store.PublishArchive(tmpPath, finished, cfg)
	if err != nil {
		log.Printf("backup schedule run: publish archive: %v", err)
		return fail(backupFailPublish, backupFailReasonPublish, verification), nil
	}
	cleanup = false
	// Record the health success timestamp only after verification and
	// atomic publication succeeded (or verification was explicitly disabled).
	d.recordBackupSuccess(finished.Format(time.RFC3339Nano))

	run := client.BackupScheduleRun{
		StartedAt:     started.Format(time.RFC3339Nano),
		FinishedAt:    finished.Format(time.RFC3339Nano),
		Trigger:       trigger,
		Status:        backupRunStatusSuccess,
		Verification:  verification,
		Artifact:      artifact.Name,
		ArtifactBytes: artifact.Size,
		Pruned:        pruned,
		DurationMS:    finished.Sub(started).Milliseconds(),
	}
	return d.completeBackupScheduleRun(run, true, finished), nil
}

// completeBackupScheduleRun updates and persists durable schedule/run state,
// audits non-HTTP (scheduled) runs, and wakes the scheduler loop.
func (d *daemon) completeBackupScheduleRun(run client.BackupScheduleRun, success bool, finished time.Time) client.BackupScheduleRunResult {
	result, err := d.backupScheduleStore().RecordRun(run, success, finished)
	if err != nil {
		log.Printf("backup schedule state: persist run: %v", err)
	}
	evType := "backup.success"
	if !success {
		evType = "backup.failure"
	}
	_, _ = d.emitNotificationEvent(client.NotificationEvent{
		ID: "backup:" + run.StartedAt + ":" + run.Status, Type: evType, State: run.Status, Reason: run.Error,
		Fields: map[string]string{
			"trigger": run.Trigger, "artifact": run.Artifact, "verification": run.Verification,
			"failureCode": run.FailureCode, "consecutiveFailures": strconv.Itoa(result.ConsecutiveFailures),
		},
	})
	d.emitBackupEvent(run)

	if run.Trigger != backupRunTriggerManual {
		d.recordBackupScheduleAudit(run, finished)
	}
	d.wakeBackupScheduler()

	return result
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
	started, _ := time.Parse(time.RFC3339Nano, run.StartedAt)
	dur := finished.Sub(started)
	if dur < 0 {
		dur = 0
	}
	d.recordMutation("backup.schedule.run", req, status, dur)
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
