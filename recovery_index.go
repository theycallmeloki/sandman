package main

// Orphan-report and incremental-checkpoint adapters. The checkpoint and scan
// live in internal/recovery; this file only preserves the daemon method
// surface used by health, storage inspection, and tests.

import (
	"sandman/internal/recovery"
)

func (d *daemon) recoveryDir() string {
	return recovery.RecoveryDir(d.state)
}

func (d *daemon) orphanReportPath() string {
	return recovery.OrphanReportPath(d.state)
}

func (d *daemon) orphanCheckpointPath() string {
	return recovery.OrphanCheckpointPath(d.state)
}

func (d *daemon) loadOrphanReport() (orphanReport, error) {
	return recovery.LoadOrphanReport(d.state)
}

// reconcileOrphanCommits surfaces finished commits that no branch ref reaches,
// via the incremental checkpoint and indexed incomplete-publication
// candidates. Startup-only.
func (d *daemon) reconcileOrphanCommits() {
	d.recoveryCoordinator().ReconcileOrphans()
}
