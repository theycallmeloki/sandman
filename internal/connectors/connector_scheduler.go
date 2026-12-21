package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/client"
)

// connectorScheduler is the per-service scheduling loop. It keeps no durable
// state of its own: nextRunAt/lastSlot on the connector record and the
// deterministic slot idempotency keys on run records are the authority, so a
// restart never replays a slot or loses a schedule.
type connectorScheduler struct {
	mu       sync.Mutex
	started  bool
	stop     chan struct{}
	wake     chan struct{}
	done     chan struct{}
	cancel   context.CancelFunc
	inflight map[string]bool
}

type dueConnector struct {
	name string
	slot time.Time
}

func parseStamp(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// scheduleLatestDueSlot returns the latest scheduled slot <= now for a
// connector whose nextRunAt is due. Missed slots after downtime coalesce into
// this single latest slot.
func scheduleLatestDueSlot(decl client.Connector, due, now time.Time) (time.Time, bool) {
	if decl.Schedule == nil || now.Before(due) {
		return time.Time{}, false
	}
	now = now.UTC()
	switch decl.Schedule.Mode {
	case "interval":
		d, err := time.ParseDuration(decl.Schedule.Interval)
		if err != nil || d <= 0 {
			return time.Time{}, false
		}
		steps := now.Sub(due) / d
		return due.UTC().Add(steps * d), true
	case "cron":
		expr := strings.TrimSpace(decl.Schedule.Cron)
		if strings.HasPrefix(expr, "@every ") {
			d, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(expr, "@every ")))
			if err != nil || d <= 0 {
				return time.Time{}, false
			}
			steps := now.Sub(due) / d
			return due.UTC().Add(steps * d), true
		}
		fields := strings.Fields(expr)
		if len(fields) != 5 {
			return time.Time{}, false
		}
		spec, err := parseCronSpec(fields)
		if err != nil {
			return time.Time{}, false
		}
		t := now.Truncate(time.Minute)
		due = due.UTC()
		for !t.Before(due) {
			if spec.matches(t) {
				return t, true
			}
			t = t.Add(-time.Minute)
		}
		return time.Time{}, false
	}
	return time.Time{}, false
}

// scheduleJitterDelay returns a deterministic per-slot start delay in
// [0,jitter]. Jitter affects only start time, never slot identity.
func scheduleJitterDelay(decl client.Connector, slot time.Time) time.Duration {
	if decl.Schedule == nil || decl.Schedule.Jitter == "" {
		return 0
	}
	d, err := time.ParseDuration(decl.Schedule.Jitter)
	if err != nil || d <= 0 {
		return 0
	}
	h := sha256.Sum256([]byte(decl.Name + "|" + strconv.FormatInt(slot.Unix(), 10)))
	n := binary.BigEndian.Uint64(h[:8])
	return time.Duration(n % uint64(d+1))
}

// scheduleSlotKey is the deterministic idempotency key for one scheduled
// slot (ADR 0008 section 5).
func scheduleSlotKey(connector string, slot time.Time) string {
	return fmt.Sprintf("connector:%s:slot:%d", connector, slot.UTC().Unix())
}

func (s *Service) activeLocked(name string) bool {
	if s.activeRunID[name] != "" {
		return true
	}
	if active, err := s.store.activeRun(name); err == nil && active != nil {
		return true
	}
	return false
}

func (s *Service) dueConnectorsLocked(now time.Time) ([]dueConnector, error) {
	entries, err := os.ReadDir(s.store.Base())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []dueConnector
	for _, name := range names {
		rec, err := s.store.loadRecord(name)
		if err != nil {
			continue
		}
		if !rec.Enabled || rec.Paused || rec.AutoPaused || rec.NeedsReset {
			continue
		}
		if rec.Definition.Schedule == nil || rec.Definition.Schedule.Mode == "manual" || rec.Definition.Schedule.Mode == "" {
			continue
		}
		due, ok := parseStamp(rec.NextRunAt)
		if !ok {
			continue
		}
		slot, ok := scheduleLatestDueSlot(rec.Definition, due, now)
		if !ok {
			continue
		}
		if start := slot.Add(scheduleJitterDelay(rec.Definition, slot)); now.Before(start) {
			continue
		}
		if s.activeLocked(name) {
			continue
		}
		out = append(out, dueConnector{name: name, slot: slot})
	}
	return out, nil
}

// DueScheduled returns the connectors whose next scheduled slot is due at
// now (latest due slot after coalescing). It is exposed for tests and
// diagnostics; due slots are not reserved or admitted by this call.
func (s *Service) DueScheduled(now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	due, err := s.dueConnectorsLocked(now)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(due))
	for i, d := range due {
		out[i] = d.name
	}
	return out, nil
}

// RunScheduled admits and executes one scheduled sync for name at slot. The
// slot identity is deterministic and idempotent: a duplicate tick or restart
// observing the same slot reuses the existing run instead of executing twice.
// The connector's nextRunAt/lastSlot advance once the run reaches a terminal
// state.
func (s *Service) RunScheduled(ctx context.Context, name string, slot time.Time) (client.ConnectorRun, error) {
	key := scheduleSlotKey(name, slot)
	run, err := s.runWithTrigger(ctx, name, client.ConnectorRunRequest{IdempotencyKey: key}, "scheduled", key)
	if err != nil {
		return run, err
	}
	if terminalRunState(run.State) {
		s.advanceSchedule(name, slot)
	}
	return run, nil
}

// advanceSchedule moves lastSlot/nextRunAt past slot, preserving the durable
// schedule grid so late runs never drift future slots.
func (s *Service) advanceSchedule(name string, slot time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.store.loadRecord(name)
	if err != nil {
		return
	}
	if rec.Definition.Schedule == nil || rec.Definition.Schedule.Mode == "manual" || rec.Definition.Schedule.Mode == "" {
		return
	}
	slot = slot.UTC()
	if prev, ok := parseStamp(rec.LastSlot); ok && prev.After(slot) {
		return
	}
	rec.LastSlot = slot.Format(time.RFC3339Nano)
	rec.NextRunAt = nextRunAtFor(rec.Definition, slot)
	if err := s.store.saveRecord(rec); err != nil {
		return
	}
	s.wakeSchedulerLocked()
}

// RunDue admits and runs every connector that is due at now (coalescing
// missed slots into the latest slot per connector). Runs are executed in
// connector-name order; each returns its terminal run record.
func (s *Service) RunDue(ctx context.Context, now time.Time) ([]client.ConnectorRun, error) {
	s.mu.Lock()
	due, err := s.dueConnectorsLocked(now)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var out []client.ConnectorRun
	for _, d := range due {
		run, err := s.RunScheduled(ctx, d.name, d.slot)
		if err != nil {
			var ce *Error
			if ok := asConnectorError(err, &ce); ok && (ce.Code == "connector_busy" || ce.Code == "connector_paused") {
				continue
			}
			return out, err
		}
		out = append(out, run)
	}
	return out, nil
}

func asConnectorError(err error, target **Error) bool {
	if err == nil {
		return false
	}
	if ce, ok := err.(*Error); ok {
		*target = ce
		return true
	}
	return false
}

// StartScheduler starts the service's scheduling loop. It is idempotent:
// calling it again only wakes the running loop. poll bounds how long a newly
// updated schedule or clock change waits before being observed.
func (s *Service) StartScheduler(poll time.Duration) {
	if poll <= 0 {
		poll = time.Second
	}
	s.scheduler.mu.Lock()
	if s.scheduler.started {
		if s.scheduler.wake != nil {
			select {
			case s.scheduler.wake <- struct{}{}:
			default:
			}
		}
		s.scheduler.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	s.scheduler.started = true
	s.scheduler.stop = stop
	s.scheduler.wake = wake
	s.scheduler.done = done
	s.scheduler.cancel = cancel
	s.scheduler.inflight = map[string]bool{}
	s.scheduler.mu.Unlock()
	go func() {
		defer close(done)
		s.schedulerLoop(ctx, stop, wake, poll)
	}()
}

// StopScheduler stops the scheduling loop and cancels any scheduled runs it
// started, waiting for the loop to exit.
func (s *Service) StopScheduler() {
	s.scheduler.mu.Lock()
	if !s.scheduler.started {
		s.scheduler.mu.Unlock()
		return
	}
	stop := s.scheduler.stop
	done := s.scheduler.done
	cancel := s.scheduler.cancel
	s.scheduler.started = false
	s.scheduler.stop = nil
	s.scheduler.wake = nil
	s.scheduler.done = nil
	s.scheduler.cancel = nil
	close(stop)
	s.scheduler.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Service) wakeScheduler() {
	s.scheduler.mu.Lock()
	s.wakeSchedulerLocked()
	s.scheduler.mu.Unlock()
}

func (s *Service) wakeSchedulerLocked() {
	if s.scheduler.started && s.scheduler.wake != nil {
		select {
		case s.scheduler.wake <- struct{}{}:
		default:
		}
	}
}

func (s *Service) schedulerLoop(ctx context.Context, stop, wake <-chan struct{}, poll time.Duration) {
	timer := time.NewTimer(poll)
	defer timer.Stop()
	for {
		select {
		case <-stop:
			return
		case <-wake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(poll)
			s.schedulerTick(ctx)
		case <-timer.C:
			s.schedulerTick(ctx)
			timer.Reset(poll)
		}
	}
}

func (s *Service) schedulerTick(ctx context.Context) {
	s.mu.Lock()
	due, err := s.dueConnectorsLocked(time.Now().UTC())
	s.mu.Unlock()
	if err != nil {
		return
	}
	for _, d := range due {
		s.scheduler.mu.Lock()
		if !s.scheduler.started || s.scheduler.inflight[d.name] || s.scheduler.inflight == nil {
			s.scheduler.mu.Unlock()
			continue
		}
		s.scheduler.inflight[d.name] = true
		s.scheduler.mu.Unlock()
		go func(d dueConnector) {
			defer func() {
				s.scheduler.mu.Lock()
				delete(s.scheduler.inflight, d.name)
				s.scheduler.mu.Unlock()
				s.wakeScheduler()
			}()
			_, _ = s.RunScheduled(ctx, d.name, d.slot)
		}(d)
	}
}
