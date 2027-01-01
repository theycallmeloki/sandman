package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"sandman/internal/publication"
	"sandman/internal/retention"
)

// Retention defaults, selection, safety predicates, planning, and execution
// live in internal/retention; these aliases preserve the daemon's existing
// flag and env defaults and test-visible spellings.
const (
	defaultJobRetention      = retention.DefaultJobRetention
	defaultJobViewRetention  = retention.DefaultJobViewRetention
	defaultDeliveryRetention = retention.DefaultDeliveryRetention
)

func deliveryRetentionFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("SANDMAN_DELIVERY_RETENTION"))
	if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
		return d
	}
	return retention.DefaultDeliveryRetention
}

// compactTerminalDeliveries compacts terminal delivery history strictly
// before cutoff. The delivery store remains authoritative; compaction writes
// a tombstone before removing the live record, so a crash is recoverable and
// retries are idempotent.
func (d *daemon) compactTerminalDeliveries(cutoff time.Time) (publication.CompactionReport, error) {
	return retention.CompactDeliveries(d.runtime().deliveryStore, cutoff)
}

func (d *daemon) deliveryRetentionSweep() {
	ret := deliveryRetentionFromEnv()
	if ret <= 0 {
		return
	}
	rep, err := d.compactTerminalDeliveries(time.Now().UTC().Add(-ret))
	if err != nil {
		log.Printf("sandman: delivery retention: %v", err)
	}
	if rep.Compacted > 0 || rep.ReclaimedBytes > 0 {
		log.Printf("sandman: delivery retention: compacted %d record(s), reclaimed %d byte(s), retained %d", rep.Compacted, rep.ReclaimedBytes, rep.Retained)
	}
}

func (d *daemon) startDeliveryRetention() {
	go guard(func() {
		d.deliveryRetentionSweep()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for range t.C {
			d.deliveryRetentionSweep()
		}
	})
}

// pruneJobScratch removes every disposable scratch tree of terminal jobs
// older than olderThan. The output commit is authoritative, while job.json,
// logs, and repos are never touched.
func (d *daemon) pruneJobScratch(olderThan time.Duration, dryRun bool) (int, error) {
	return d.pruneJobDirs(olderThan, dryRun, retention.ScratchDirs())
}

// pruneJobViews removes only the view, datum, and tmp trees.
func (d *daemon) pruneJobViews(olderThan time.Duration, dryRun bool) (int, error) {
	return d.pruneJobDirs(olderThan, dryRun, retention.ViewDirs())
}

func (d *daemon) pruneJobDirs(olderThan time.Duration, dryRun bool, dirs []string) (int, error) {
	n, _, err := d.pruneJobDirsPage(olderThan, dryRun, dirs, 0, "")
	return n, err
}

// pruneJobDirsPage walks the rebuildable job index in bounded id-sorted
// batches, processes at most limit matching jobs (0 = all), and returns the
// cursor for the next page.
func (d *daemon) pruneJobDirsPage(olderThan time.Duration, dryRun bool, dirs []string, limit int, after string) (int, string, error) {
	return d.retentionEngine().PruneJobDirs(time.Now(), olderThan, dryRun, dirs, limit, after)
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
	d.startLogRetention()
	d.startDeliveryRetention()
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
	HasMore   bool   `json:"hasMore,omitempty"`
	Next      string `json:"next,omitempty"`
}

// pruneJobsH serves POST /api/v1/jobs/prune. An empty body uses the
// daemon's configured retention; an explicit olderThan must parse as a
// positive duration. A partial removal still reports the count it pruned.
func (d *daemon) pruneJobsH(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		OlderThan string `json:"olderThan"`
		DryRun    bool   `json:"dryRun"`
		Limit     int    `json:"limit"`
		After     string `json:"after"`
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
	n, next, err := d.pruneJobDirsPage(olderThan, body.DryRun, retention.ScratchDirs(), body.Limit, body.After)
	if err != nil {
		return fmt.Errorf("pruned %d job(s): %w", n, err)
	}
	writeJSON(w, pruneJobsResponse{
		OlderThan: olderThan.String(),
		DryRun:    body.DryRun,
		Jobs:      n,
		HasMore:   next != "",
		Next:      next,
	})
	return nil
}
