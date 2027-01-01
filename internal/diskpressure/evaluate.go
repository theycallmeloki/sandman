package diskpressure

import (
	"fmt"
	"log"
	"time"

	"sandman/client"
)

// Reclaim runs the daemon's retention policy. Evaluate never calls it with
// the manager locked, so the retention engine can request pressure status.
type Reclaim func(time.Time) (client.RetentionApplyResult, error)

// Evaluate applies one sample. A nil callback selects status-only evaluation.
// Manual reclaim ignores pressure and cooldown but still respects an active run.
func (m *Manager) Evaluate(now time.Time, storage client.StorageHealth, reclaim Reclaim, manual bool) (client.DiskPressureStatus, error) {
	m.mu.Lock()
	next := m.state
	next.State = computeState(m.cfg, storage, m.state.State)
	next.Paused = next.State == client.DiskPressureStateCritical
	next.Reason = reason(m.cfg, storage, next.State)
	next.LastEvaluatedAt = now.UTC().Format(time.RFC3339Nano)
	transitioned := next.State != m.state.State
	if transitioned {
		next.PreviousState = m.state.State
		next.LastTransitionAt = next.LastEvaluatedAt
	}
	run := reclaim != nil && !m.reclaiming && (manual || next.due(m.cfg, now))
	if transitioned || run || m.cfg.Enabled {
		if err := m.saveStateLocked(next); err != nil {
			m.mu.Unlock()
			return client.DiskPressureStatus{}, fmt.Errorf("persist disk pressure state: %w", err)
		}
	}
	m.state = next
	if !run {
		st := m.statusLocked(now, storage)
		m.mu.Unlock()
		return st, nil
	}
	m.reclaiming = true
	m.mu.Unlock()

	trigger := next.State
	if manual {
		trigger = "manual"
	}
	result, err := reclaim(now)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reclaiming = false
	m.recordReclaimLocked(now, next.State, trigger, result, err)
	return m.statusLocked(now, storage), nil
}

func (s stateFile) due(cfg client.DiskPressureConfig, now time.Time) bool {
	if cfg.ReclaimMode != reclaimAuto || (s.State != client.DiskPressureStateCritical && s.State != client.DiskPressureStateWarning) {
		return false
	}
	deadline, err := time.Parse(time.RFC3339Nano, s.NextReclaimAt)
	return err != nil || !now.Before(deadline)
}

func (m *Manager) recordReclaimLocked(now time.Time, before, trigger string, res client.RetentionApplyResult, rerr error) {
	reclaim := &client.DiskPressureReclaim{
		At: now.UTC().Format(time.RFC3339Nano), Trigger: trigger, StateBefore: before, Applied: res.Applied,
		TotalRemoved: res.TotalRemoved, ReclaimedBytes: res.ReclaimedBytes,
		Errors: append([]string(nil), res.Errors...), Skipped: append([]string(nil), res.Skipped...),
	}
	if rerr != nil {
		reclaim.Error = rerr.Error()
	}
	m.state.LastReclaim = reclaim
	m.state.ReclaimCount++
	if rerr != nil {
		m.state.ReclaimFailures++
	}
	interval, perr := time.ParseDuration(m.cfg.ReclaimInterval)
	if perr != nil || interval <= 0 {
		interval = 5 * time.Minute
	}
	m.state.NextReclaimAt = now.UTC().Add(interval).Format(time.RFC3339Nano)

	// Retention has already run. Keep its cooldown and counters in memory
	// even if their durable checkpoint must wait until another evaluation.
	if err := m.saveStateLocked(m.state); err != nil {
		log.Printf("disk pressure: persist reclaim outcome: %v", err)
	}
}
