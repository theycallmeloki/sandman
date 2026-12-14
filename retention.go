package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// defaultJobRetention bounds how long a terminal job's scratch survives.
// Pipeline jobs materialize their input and output under
// <state>/jobs/<id>/{in,out}; those trees are not authoritative (the output
// commit is) and were historically never removed, so a long-lived fabric
// accumulates millions of small files and can exhaust the state
// filesystem's inodes even when block space remains. Seven days keeps
// recent debugging material and still bounds growth.
const defaultJobRetention = 168 * time.Hour

// defaultJobViewRetention bounds the per-job input view and per-datum scratch.
// Those trees are only needed while a job runs (and briefly for debugging),
// yet they hold thousands of small files each; leaving them for the full
// in/out retention is what exhausts inodes on a busy fabric. Six hours keeps
// recent failures inspectable without accumulating a week of views.
const defaultJobViewRetention = 6 * time.Hour

// pruneJobScratch removes every disposable scratch tree of terminal jobs
// whose Finished timestamp (or job.json mtime for older records without one)
// is older than olderThan. The scratch set is in, out, view, datum, and tmp:
// the output commit is authoritative, while job.json, logs, and repos are
// never touched.
//
// The sweep is serialized by retentionMu so the startup/ticker loop and an
// operator-triggered prune cannot walk and delete the same trees at once.
func (d *daemon) pruneJobScratch(olderThan time.Duration, dryRun bool) (int, error) {
	return d.pruneJobDirs(olderThan, dryRun, []string{"in", "out", "view", "datum", "tmp"})
}

// pruneJobViews removes only the view, datum, and tmp trees. It runs on a
// shorter schedule than the full scratch prune because those trees are the
// inode-heavy part of a terminal job.
func (d *daemon) pruneJobViews(olderThan time.Duration, dryRun bool) (int, error) {
	return d.pruneJobDirs(olderThan, dryRun, []string{"view", "datum", "tmp"})
}

func (d *daemon) pruneJobDirs(olderThan time.Duration, dryRun bool, dirs []string) (int, error) {
	if olderThan <= 0 {
		return 0, fmt.Errorf("job retention must be a positive duration")
	}
	d.retentionMu.Lock()
	defer d.retentionMu.Unlock()

	entries, err := os.ReadDir(filepath.Join(d.state, "jobs"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	now := time.Now()
	pruned := 0
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		rec, err := d.loadJobRec(id)
		if err != nil {
			// A missing or corrupt record is not a prune candidate: leave
			// the directory for the explicit delete path to handle.
			continue
		}
		switch rec.State {
		case stateRunning, stateQueued, stateStandby, statePaused:
			continue
		}
		if d.jobIsLive(id) {
			continue
		}
		finished := time.Time{}
		if rec.Finished != "" {
			if t, err := time.Parse(time.RFC3339Nano, rec.Finished); err == nil {
				finished = t
			}
		}
		if finished.IsZero() {
			if info, err := os.Stat(filepath.Join(d.jobDir(id), "job.json")); err == nil {
				finished = info.ModTime()
			}
		}
		if finished.IsZero() || now.Sub(finished) < olderThan {
			continue
		}
		present := false
		for _, sub := range dirs {
			if pathExists(filepath.Join(d.jobDir(id), sub)) {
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
		for _, sub := range dirs {
			path := filepath.Join(d.jobDir(id), sub)
			if !pathExists(path) {
				continue
			}
			if err := os.RemoveAll(path); err != nil {
				errs = append(errs, fmt.Errorf("job %s: %s: %w", id, sub, err))
			}
		}
		pruned++
	}
	return pruned, errors.Join(errs...)
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// jobIsLive reports whether the daemon's in-memory registry still holds
// the job. A persisted terminal state can lag a settle that is still
// unwinding, and the registry is the authoritative live signal.
func (d *daemon) jobIsLive(id string) bool {
	d.jobsMu.Lock()
	defer d.jobsMu.Unlock()
	_, ok := d.running[id]
	return ok
}

// startJobRetention runs the retention sweep at startup and then hourly.
// The first sweep is deliberately asynchronous: startup must not wait on a
// state directory with millions of files.
func (d *daemon) startJobRetention() {
	if d.jobRetention <= 0 && d.jobViewRetention <= 0 {
		return
	}
	go guard(func() {
		d.jobRetentionSweep()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for range t.C {
			d.jobRetentionSweep()
		}
	})
}

func (d *daemon) jobRetentionSweep() {
	if d.jobRetention > 0 {
		n, err := d.pruneJobScratch(d.jobRetention, false)
		if err != nil {
			log.Printf("sandman: job retention: %v", err)
		}
		if n > 0 {
			log.Printf("sandman: job retention: pruned scratch for %d job(s) older than %s", n, d.jobRetention)
		}
	}
	if d.jobViewRetention > 0 {
		n, err := d.pruneJobViews(d.jobViewRetention, false)
		if err != nil {
			log.Printf("sandman: job view retention: %v", err)
		}
		if n > 0 {
			log.Printf("sandman: job view retention: pruned view/datum scratch for %d job(s) older than %s", n, d.jobViewRetention)
		}
	}
}

// pruneJobsResponse is the durable result of POST /api/v1/jobs/prune.
type pruneJobsResponse struct {
	OlderThan string `json:"olderThan"`
	DryRun    bool   `json:"dryRun"`
	Jobs      int    `json:"jobs"`
}

// pruneJobsH serves POST /api/v1/jobs/prune. An empty body uses the
// daemon's configured retention; an explicit olderThan must parse as a
// positive duration. A partial removal still reports the count it pruned.
func (d *daemon) pruneJobsH(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		OlderThan string `json:"olderThan"`
		DryRun    bool   `json:"dryRun"`
	}
	if err := decodeBody(r, &body); err != nil {
		return fmt.Errorf("invalid request body")
	}
	olderThan := d.jobRetention
	if body.OlderThan != "" {
		dur, err := time.ParseDuration(body.OlderThan)
		if err != nil || dur <= 0 {
			return fmt.Errorf("olderThan: want a positive duration such as 168h")
		}
		olderThan = dur
	}
	if olderThan <= 0 {
		return fmt.Errorf("job retention is disabled; pass olderThan")
	}
	n, err := d.pruneJobScratch(olderThan, body.DryRun)
	if err != nil {
		return fmt.Errorf("pruned %d job(s): %w", n, err)
	}
	writeJSON(w, pruneJobsResponse{OlderThan: olderThan.String(), DryRun: body.DryRun, Jobs: n})
	return nil
}
