package main

// The daemon provides storage samples, safe retention, and job admission
// integration. Thresholds and durable status live in internal/diskpressure.

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/diskpressure"
	"sandman/internal/stateinventory"
)

func (d *daemon) diskPressureManager() (*diskpressure.Manager, error) {
	if d.state == "" {
		return diskpressure.Open("")
	}
	rt := d.runtime()
	rt.diskPressureInitMu.Lock()
	defer rt.diskPressureInitMu.Unlock()
	if rt.diskPressureMgr != nil {
		return rt.diskPressureMgr, nil
	}

	m, err := diskpressure.Open(filepath.Join(d.state, stateinventory.RootDiskPressure))
	if err != nil {
		return nil, err
	}
	rt.diskPressureMgr = m
	return m, nil
}

func (d *daemon) runDiskPressureReclaim(now time.Time) (client.RetentionApplyResult, error) {
	if fn := d.runtime().diskPressureReclaimFn; fn != nil {
		return fn(now)
	}
	return d.applyRetention(true, now)
}

func (d *daemon) evaluateDiskPressure(now time.Time, allowReclaim, forceReclaim bool) (client.DiskPressureStatus, error) {
	m, err := d.diskPressureManager()
	if err != nil {
		return client.DiskPressureStatus{}, err
	}

	var reclaim diskpressure.Reclaim
	if allowReclaim {
		reclaim = d.runDiskPressureReclaim
	}
	return m.Evaluate(now, d.storageHealth(), reclaim, forceReclaim)
}

func (d *daemon) setDiskPressureConfig(cfg client.DiskPressureConfig) (client.DiskPressureStatus, error) {
	m, err := d.diskPressureManager()
	if err != nil {
		return client.DiskPressureStatus{}, err
	}
	if err := m.SetConfig(cfg); err != nil {
		return client.DiskPressureStatus{}, err
	}
	return m.Evaluate(time.Now(), d.storageHealth(), nil, false)
}

func (d *daemon) diskPressureStatusNow() (client.DiskPressureStatus, error) {
	return d.evaluateDiskPressure(time.Now(), false, false)
}

func (d *daemon) startDiskPressureMonitor() {
	if d.state == "" {
		return
	}
	rt := d.runtime()
	rt.diskPressureInitMu.Lock()
	if rt.diskPressureStarted {
		rt.diskPressureInitMu.Unlock()
		return
	}
	rt.diskPressureStarted = true
	rt.diskPressureInitMu.Unlock()
	go guard(func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for now := range ticker.C {
			_, _ = d.evaluateDiskPressure(now, true, false)
		}
	})
}

type daemonJobDiskPressure struct{ d *daemon }

func (g daemonJobDiskPressure) Check(pl pipelineRec, rec *jobRec) error {
	st, err := g.d.evaluateDiskPressure(time.Now(), true, false)
	if err != nil {
		return fmt.Errorf("disk_pressure_evaluation: %w", err)
	}

	decision := diskpressure.AdmissionDecision(st)
	if decision == nil {
		return nil
	}
	if rec != nil {
		rec.DiskPressure = decision
	}
	return fmt.Errorf("disk_pressure_paused: %s", strings.TrimSpace(st.Reason))
}
