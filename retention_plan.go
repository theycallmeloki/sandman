package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"sandman/client"
	"sandman/internal/publication"
)

func durationPolicy(d time.Duration) string {
	if d <= 0 {
		return "0"
	}
	return d.String()
}

func (d *daemon) activeJobCount() int {
	d.jobsMu.Lock()
	defer d.jobsMu.Unlock()
	return len(d.running)
}

func (d *daemon) pendingDeliveryCount() int {
	n := len(d.unresolvedCommitDeliveries())
	if recs, err := d.allTriggerDeliveriesChecked(); err == nil {
		n += len(recs)
	}
	return n
}

// retentionPlan is read-only: it computes what configured age policies would
// remove, while leaving active jobs, pending/retryable deliveries, open
// commits, and referenced blobs untouched.
func (d *daemon) retentionPlan(now time.Time) (client.RetentionPlan, error) {
	logCfg := d.logConfig()
	deliveryRet := deliveryRetentionFromEnv()
	plan := client.RetentionPlan{
		GeneratedAt: now.UTC().Format(time.RFC3339Nano),
		Policies: client.RetentionPolicies{
			JobScratch:         durationPolicy(d.jobRetention),
			JobViews:           durationPolicy(d.jobViewRetention),
			Logs:               durationPolicy(logCfg.Retention),
			TerminalDeliveries: durationPolicy(deliveryRet),
		},
		ActiveJobs:        d.activeJobCount(),
		PendingDeliveries: d.pendingDeliveryCount(),
	}

	jobs, err := d.planJobScratch(now)
	if err != nil {
		return plan, fmt.Errorf("retention plan: job scratch: %w", err)
	}
	logs, err := d.planLogs(now)
	if err != nil {
		return plan, fmt.Errorf("retention plan: logs: %w", err)
	}
	deliveries, err := d.planDeliveries(now, deliveryRet)
	if err != nil {
		return plan, fmt.Errorf("retention plan: deliveries: %w", err)
	}
	blobs, err := d.planReclaimableBlobs(now)
	if err != nil {
		return plan, fmt.Errorf("retention plan: blobs: %w", err)
	}
	plan.Categories = []client.RetentionCategory{jobs, logs, deliveries, blobs}
	for _, c := range plan.Categories {
		plan.TotalRemove += c.Remove
		plan.TotalRemoveBytes += c.RemoveBytes
	}
	if plan.ActiveJobs > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d active job(s) protect their scratch and block blob GC during apply", plan.ActiveJobs))
	}
	if plan.PendingDeliveries > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d pending delivery record(s) are protected from delivery compaction", plan.PendingDeliveries))
	}
	return plan, nil
}

func (d *daemon) planJobScratch(now time.Time) (client.RetentionCategory, error) {
	cat := client.RetentionCategory{Name: "terminal_jobs_scratch"}
	if d.jobRetention <= 0 && d.jobViewRetention <= 0 {
		cat.Detail = "job scratch retention disabled"
		return cat, nil
	}
	if err := d.ensureJobIndex(); err != nil {
		return cat, err
	}
	cursor := ""
	for {
		batch, next, err := d.jobIndexBatch(cursor, defaultLogPruneBatch)
		if err != nil {
			return cat, err
		}
		if len(batch) == 0 {
			break
		}
		for _, j := range batch {
			switch j.State {
			case stateRunning, stateQueued, stateStandby, statePaused:
				cat.Protected++
				continue
			}
			if d.jobIsLive(j.ID) {
				cat.Protected++
				continue
			}
			finished := timeStart(j.Finished)
			if finished.IsZero() {
				if info, err := os.Stat(filepath.Join(d.jobDir(j.ID), "job.json")); err == nil {
					finished = info.ModTime()
				}
			}
			if finished.IsZero() {
				cat.Retained++
				continue
			}
			eligible := false
			var bytes int64
			for _, sub := range []string{"in", "out", "view", "datum", "tmp"} {
				ret := d.jobRetention
				if sub == "view" || sub == "datum" || sub == "tmp" {
					ret = d.jobViewRetention
					if ret <= 0 {
						ret = d.jobRetention
					}
				}
				if ret <= 0 || now.Sub(finished) < ret {
					continue
				}
				p := filepath.Join(d.jobDir(j.ID), sub)
				if info, err := os.Stat(p); err == nil && info.IsDir() {
					eligible = true
					bytes += dirSizeBytes(p)
				}
			}
			if eligible {
				cat.Remove++
				cat.RemoveBytes += bytes
			} else {
				cat.Retained++
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return cat, nil
}

func (d *daemon) planLogs(now time.Time) (client.RetentionCategory, error) {
	cat := client.RetentionCategory{Name: "logs"}
	ret := d.logConfig().Retention
	if ret <= 0 {
		cat.Detail = "log retention disabled"
		return cat, nil
	}
	entries, err := os.ReadDir(filepath.Join(d.state, "logs"))
	if err != nil {
		if os.IsNotExist(err) {
			return cat, nil
		}
		return cat, err
	}
	cutoff := now.Add(-ret)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id, ok := logIDFromFile(e.Name())
		if !ok {
			continue
		}
		if d.jobIsLive(id) {
			cat.Protected++
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			cat.Remove++
			cat.RemoveBytes += info.Size()
		} else {
			cat.Retained++
		}
	}
	return cat, nil
}

func deliveryRecordTime(rec publication.Record, path string) time.Time {
	for _, v := range []string{rec.FinishedAt, rec.CreatedAt} {
		if t, ok := parseHealthTime(v); ok {
			return t
		}
	}
	if info, err := os.Stat(path); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

func deliveryHasRetryableSubscriber(rec publication.Record) bool {
	for _, out := range rec.Subscribers {
		if out.State == publication.SubscriberStatePending || out.State == publication.SubscriberStateFailed {
			return true
		}
	}
	return false
}

func (d *daemon) planDeliveries(now time.Time, retention time.Duration) (client.RetentionCategory, error) {
	cat := client.RetentionCategory{Name: "terminal_deliveries"}
	if retention <= 0 {
		cat.Detail = "delivery retention disabled"
		return cat, nil
	}
	store := d.runtime().deliveryStore
	cutoff := now.Add(-retention)
	for _, rec := range store.All() {
		if rec.State != publication.StateDelivered && rec.State != publication.StateSuppressed {
			cat.Protected++
			continue
		}
		if deliveryHasRetryableSubscriber(rec) {
			cat.Protected++
			continue
		}
		path := store.Path(rec.Key)
		info, err := os.Stat(path)
		if err != nil {
			continue // already compacted / absent live record
		}
		if deliveryRecordTime(rec, path).Before(cutoff) {
			cat.Remove++
			cat.RemoveBytes += info.Size()
		} else {
			cat.Retained++
		}
	}
	return cat, nil
}

func (d *daemon) planReclaimableBlobs(now time.Time) (client.RetentionCategory, error) {
	cat := client.RetentionCategory{Name: "unreferenced_blobs"}
	var healthRep client.HealthReport
	ref, err := d.collectOpenCommitHealth(now, &healthRep)
	if err != nil {
		return cat, err
	}
	reclaim := d.reclaimableStorage(ref)
	if !reclaim.Known {
		cat.Detail = "object store unknown"
		return cat, nil
	}
	cat.Remove = reclaim.Objects
	cat.RemoveBytes = reclaim.Bytes
	if healthRep.StaleOpenCommits > 0 {
		cat.Detail = fmt.Sprintf("%d stale open commit(s) referenced blobs are protected", healthRep.StaleOpenCommits)
	}
	return cat, nil
}

// applyRetention is the separately gated destructive path. The caller must
// pass confirm=true; dry-run callers use retentionPlan instead. Job scratch,
// logs, terminal deliveries, and unreferenced blobs each retain their safety
// guards, and active jobs block blob GC.
func (d *daemon) applyRetention(confirm bool, now time.Time) (client.RetentionApplyResult, error) {
	if !confirm {
		return client.RetentionApplyResult{}, errors.New("retention apply requires explicit confirmation")
	}
	plan, err := d.retentionPlan(now)
	if err != nil {
		return client.RetentionApplyResult{}, err
	}
	res := client.RetentionApplyResult{
		Applied:         true,
		Categories:      append([]client.RetentionCategory(nil), plan.Categories...),
		TotalRemoved:    plan.TotalRemove,
		ReclaimedBytes:  plan.TotalRemoveBytes,
		PlanGeneratedAt: plan.GeneratedAt,
	}
	var errs []error
	if d.jobRetention > 0 {
		if _, err := d.pruneJobScratch(d.jobRetention, false); err != nil {
			errs = append(errs, fmt.Errorf("job scratch: %w", err))
		}
	}
	if d.jobViewRetention > 0 {
		if _, err := d.pruneJobViews(d.jobViewRetention, false); err != nil {
			errs = append(errs, fmt.Errorf("job views: %w", err))
		}
	}
	if ret := d.logConfig().Retention; ret > 0 {
		if _, _, err := d.pruneLogs(ret, false, 0, ""); err != nil {
			errs = append(errs, fmt.Errorf("logs: %w", err))
		}
	}
	if ret := deliveryRetentionFromEnv(); ret > 0 {
		if _, err := d.compactTerminalDeliveries(now.Add(-ret)); err != nil {
			errs = append(errs, fmt.Errorf("terminal deliveries: %w", err))
		}
	}
	if plan.ActiveJobs > 0 {
		res.Skipped = append(res.Skipped, "unreferenced_blobs: active jobs must settle before blob GC")
	} else if err := d.collectGarbage(); err != nil {
		errs = append(errs, fmt.Errorf("unreferenced blobs: %w", err))
	}
	for _, e := range errs {
		res.Errors = append(res.Errors, e.Error())
	}
	if len(errs) > 0 {
		res.Applied = false
	}
	return res, nil
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return nil
		}
		if info, err := de.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// logIDFromFile and timeStart are provided by logs_retention.go and jobs.go.
