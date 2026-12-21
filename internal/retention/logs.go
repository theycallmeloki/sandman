package retention

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

// LogJobID maps a logs-directory entry to its job id; false for unrelated
// files. Rotated archives are <jobid>.jsonl.<n>.
func LogJobID(name string) (string, bool) {
	idx := strings.Index(name, ".jsonl")
	if idx <= 0 {
		return "", false
	}
	suffix := name[idx+len(".jsonl"):]
	if suffix != "" {
		if !strings.HasPrefix(suffix, ".") {
			return "", false
		}
		if _, err := strconv.Atoi(strings.TrimPrefix(suffix, ".")); err != nil {
			return "", false
		}
	}
	return name[:idx], true
}

// PruneLogs deletes log files (active and rotated) for job ids whose logs
// are older than olderThan and whose job is terminal or gone. Live and
// non-terminal job logs are always preserved. Entries are processed in
// id-sorted pages bounded by limit (0 = all), with after as the pagination
// cursor. dryRun selects without deleting.
func PruneLogs(stateDir string, jobs JobSource, now time.Time, olderThan time.Duration, dryRun bool, limit int, after string) (int, string, error) {
	return pruneLogsWithPolicy(stateDir, jobs, now, olderThan, dryRun, limit, after, Policy{}, nil)
}

func pruneLogsWithPolicy(stateDir string, jobs JobSource, now time.Time, olderThan time.Duration, dryRun bool, limit int, after string, base Policy, policyFor func(client.Job) Policy) (int, string, error) {
	if olderThan <= 0 && policyFor == nil {
		return 0, "", fmt.Errorf("log retention must be a positive duration")
	}
	if limit < 0 {
		return 0, "", fmt.Errorf("limit must be non-negative")
	}
	if jobs == nil {
		return 0, "", errors.New("log retention: no job source")
	}
	logsDir := logsRoot(stateDir)
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, "", nil
		}
		return 0, "", err
	}
	type fileEnt struct {
		name string
		mod  time.Time
	}
	byID := map[string][]fileEnt{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id, ok := LogJobID(e.Name())
		if !ok {
			continue
		}
		var mod time.Time
		if info, err := e.Info(); err == nil {
			mod = info.ModTime()
		}
		byID[id] = append(byID[id], fileEnt{name: e.Name(), mod: mod})
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	start := 0
	if after != "" {
		start = sort.SearchStrings(ids, after)
		if start < len(ids) && ids[start] == after {
			start++
		}
	}
	if err := jobs.Prepare(); err != nil {
		return 0, "", err
	}
	baseCutoff := now.Add(-olderThan)
	pruned := 0
	var errs []error
	next := ""
	processed := 0
	for _, id := range ids[start:] {
		if limit > 0 && processed >= limit {
			next = ids[processed+start-1]
			break
		}
		processed++
		if jobs.Live(id) {
			continue
		}
		job, known, err := jobs.Lookup(id)
		if err != nil {
			return pruned, next, errors.Join(append(errs, err)...)
		}
		if known && JobProtected(job.State) {
			continue
		}
		newest := time.Time{}
		for _, f := range byID[id] {
			if f.mod.After(newest) {
				newest = f.mod
			}
		}
		if known && job.Finished != "" {
			if finished := parseTime(job.Finished); finished.After(newest) {
				newest = finished
			}
		}
		cutoff := baseCutoff
		if policyFor != nil {
			pol := base
			if known {
				pol = policyFor(job)
			}
			if pol.Logs <= 0 {
				continue
			}
			cutoff = now.Add(-pol.Logs)
		}
		if newest.IsZero() || !newest.Before(cutoff) {
			continue
		}
		if dryRun {
			pruned++
			continue
		}
		removed := false
		for _, f := range byID[id] {
			if err := os.Remove(filepath.Join(logsDir, f.name)); err != nil && !os.IsNotExist(err) {
				errs = append(errs, err)
			} else {
				removed = true
			}
		}
		if removed {
			pruned++
		}
	}
	return pruned, next, errors.Join(errs...)
}

// PlanLogs computes what log retention would remove without touching state.
// Live jobs and non-terminal persisted jobs are protected; orphaned log
// files with no job record are eligible once past the cutoff.
func PlanLogs(stateDir string, jobs JobSource, now time.Time, retention time.Duration) (client.RetentionCategory, error) {
	return planLogsWithPolicy(stateDir, jobs, now, Policy{Logs: retention}, nil)
}

func planLogsWithPolicy(stateDir string, jobs JobSource, now time.Time, base Policy, policyFor func(client.Job) Policy) (client.RetentionCategory, error) {
	cat := client.RetentionCategory{Name: stateinventory.RetentionCategory(stateinventory.RetentionLogs)}
	if policyFor == nil && base.Logs <= 0 {
		cat.Detail = "log retention disabled"
		return cat, nil
	}
	if jobs == nil {
		return cat, errors.New("log plan: no job source")
	}
	if err := jobs.Prepare(); err != nil {
		return cat, err
	}
	entries, err := os.ReadDir(logsRoot(stateDir))
	if err != nil {
		if os.IsNotExist(err) {
			return cat, nil
		}
		return cat, err
	}
	baseCutoff := now.Add(-base.Logs)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id, ok := LogJobID(e.Name())
		if !ok {
			continue
		}
		if jobs.Live(id) {
			cat.Protected++
			continue
		}
		job, known, err := jobs.Lookup(id)
		if err != nil {
			return cat, err
		}
		if known && JobProtected(job.State) {
			cat.Protected++
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		newest := info.ModTime()
		if known && job.Finished != "" {
			if finished := parseTime(job.Finished); finished.After(newest) {
				newest = finished
			}
		}
		cutoff := baseCutoff
		if policyFor != nil {
			pol := base
			if known {
				pol = policyFor(job)
			}
			if pol.Logs <= 0 {
				cat.Retained++
				continue
			}
			cutoff = now.Add(-pol.Logs)
		}
		if newest.Before(cutoff) {
			cat.Remove++
			cat.RemoveBytes += info.Size()
		} else {
			cat.Retained++
		}
	}
	return cat, nil
}
