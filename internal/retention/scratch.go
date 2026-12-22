package retention

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

func jobFinished(stateDir string, j client.Job) time.Time {
	finished := parseTime(j.Finished)
	if finished.IsZero() {
		if info, err := os.Stat(jobRecordPath(stateDir, j.ID)); err == nil {
			finished = info.ModTime()
		}
	}
	return finished
}

// PruneJobDirs removes disposable scratch subtrees from terminal jobs whose
// Finished timestamp (or job.json mtime for legacy records without one) is
// older than olderThan. Non-terminal and live jobs are protected, job
// records/logs/repos are never touched, and dryRun performs selection only.
// Entries are walked in the job source's deterministic id order; limit/after
// bound one page and return the next cursor. mu optionally serializes sweeps.
func PruneJobDirs(stateDir string, jobs JobSource, now time.Time, olderThan time.Duration, dryRun bool, dirs []string, limit int, after string, mu *sync.Mutex) (int, string, error) {
	return pruneJobDirsWithPolicy(stateDir, jobs, now, olderThan, dryRun, dirs, limit, after, mu, nil)
}

func pruneJobDirsWithPolicy(stateDir string, jobs JobSource, now time.Time, olderThan time.Duration, dryRun bool, dirs []string, limit int, after string, mu *sync.Mutex, policyFor func(client.Job) Policy) (int, string, error) {
	if olderThan <= 0 {
		return 0, "", fmt.Errorf("job retention must be a positive duration")
	}
	if limit < 0 {
		return 0, "", fmt.Errorf("limit must be non-negative")
	}
	// Only disposable per-job scratch subtrees may be selected. A caller
	// cannot pass an absolute/traversal path or an authoritative sibling root
	// (for example dispositions) into the retention execution path.
	for _, sub := range dirs {
		if !IsScratchDir(sub) && !IsViewDir(sub) {
			return 0, "", fmt.Errorf("job retention: invalid scratch directory %q", sub)
		}
	}
	if mu != nil {
		mu.Lock()
		defer mu.Unlock()
	}
	if jobs == nil {
		return 0, "", errors.New("job retention: no job source")
	}
	if err := jobs.Prepare(); err != nil {
		return 0, "", err
	}

	pruned := 0
	processed := 0
	last := ""
	var errs []error
	cursor := after
	for {
		batchSize := DefaultPruneBatch
		if limit > 0 {
			if remain := limit - processed; remain < batchSize {
				batchSize = remain
			}
			if batchSize <= 0 {
				return pruned, last, errors.Join(errs...)
			}
		}
		batch, nextBatch, err := jobs.Batch(cursor, batchSize)
		if err != nil {
			return pruned, last, errors.Join(errors.Join(errs...), err)
		}
		if len(batch) == 0 {
			return pruned, "", errors.Join(errs...)
		}
		for _, j := range batch {
			if limit > 0 && processed >= limit {
				return pruned, last, errors.Join(errs...)
			}
			processed++
			last = j.ID
			if JobScratchProtected(j, jobs.Live(j.ID)) {
				continue
			}
			info, statErr := os.Stat(jobRecordPath(stateDir, j.ID))
			if statErr != nil {
				// A missing or corrupt record is not a prune candidate:
				// leave the directory for the explicit delete path.
				continue
			}
			finished := parseTime(j.Finished)
			if finished.IsZero() {
				finished = info.ModTime()
			}
			if finished.IsZero() {
				continue
			}
			eligibleDirs := make([]string, 0, len(dirs))
			if policyFor == nil {
				if now.Sub(finished) < olderThan {
					continue
				}
				eligibleDirs = append(eligibleDirs, dirs...)
			} else {
				pol := policyFor(j)
				for _, sub := range dirs {
					ret := subdirRetention(sub, pol.JobScratch, pol.JobViews)
					if ret > 0 && now.Sub(finished) >= ret {
						eligibleDirs = append(eligibleDirs, sub)
					}
				}
			}
			present := false
			for _, sub := range eligibleDirs {
				if pathExists(filepath.Join(jobsRoot(stateDir), j.ID, sub)) {
					present = true
					break
				}
			}
			if !present {
				continue
			}
			if dryRun {
				pruned++
				continue
			}
			for _, sub := range eligibleDirs {
				path := filepath.Join(jobsRoot(stateDir), j.ID, sub)
				if !pathExists(path) {
					continue
				}
				if err := os.RemoveAll(path); err != nil {
					errs = append(errs, fmt.Errorf("job %s: %s: %w", j.ID, sub, err))
				}
			}
			pruned++
		}
		if nextBatch == "" {
			return pruned, "", errors.Join(errs...)
		}
		if limit > 0 && processed >= limit {
			return pruned, last, errors.Join(errs...)
		}
		cursor = nextBatch
	}
}

// PlanJobScratch computes what configured job scratch and view retention
// would remove without touching state. Active/live/non-terminal jobs are
// counted as protected; recent/missing jobs are retained.
func PlanJobScratch(stateDir string, jobs JobSource, now time.Time, jobRetention, viewRetention time.Duration) (client.RetentionCategory, error) {
	return planJobScratchWithPolicy(stateDir, jobs, now, Policy{JobScratch: jobRetention, JobViews: viewRetention}, nil)
}

func planJobScratchWithPolicy(stateDir string, jobs JobSource, now time.Time, base Policy, policyFor func(client.Job) Policy) (client.RetentionCategory, error) {
	cat := client.RetentionCategory{Name: stateinventory.RetentionCategory(stateinventory.RetentionScratch)}
	if policyFor == nil && base.JobScratch <= 0 && base.JobViews <= 0 {
		cat.Detail = "job scratch retention disabled"
		return cat, nil
	}
	if jobs == nil {
		return cat, errors.New("job scratch plan: no job source")
	}
	if err := jobs.Prepare(); err != nil {
		return cat, err
	}
	cursor := ""
	for {
		batch, next, err := jobs.Batch(cursor, DefaultPruneBatch)
		if err != nil {
			return cat, err
		}
		if len(batch) == 0 {
			break
		}
		for _, j := range batch {
			if JobScratchProtected(j, jobs.Live(j.ID)) {
				cat.Protected++
				continue
			}
			finished := jobFinished(stateDir, j)
			if finished.IsZero() {
				cat.Retained++
				continue
			}
			pol := base
			if policyFor != nil {
				pol = policyFor(j)
			}
			eligible := false
			var bytes int64
			for _, sub := range ScratchDirs() {
				ret := subdirRetention(sub, pol.JobScratch, pol.JobViews)
				if ret <= 0 || now.Sub(finished) < ret {
					continue
				}
				p := filepath.Join(jobsRoot(stateDir), j.ID, sub)
				if osStatDir(p) {
					eligible = true
					bytes += DirSizeBytes(p)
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
