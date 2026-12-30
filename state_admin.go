package main

// State administration: metadata integrity validation and full state reset.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sandman/internal/stateinventory"
)

// checkMetadata verifies the control-plane metadata parses, tolerating
// missing records but not corrupted ones.
func (d *daemon) checkMetadata() error {
	pdir := filepath.Join(d.state, "pipelines")
	if entries, err := os.ReadDir(pdir); err == nil {
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(pdir, e.Name())); err == nil && !json.Valid(b) {
				return fmt.Errorf("pipeline record %s is not valid JSON", e.Name())
			}
		}
	}
	jdir := filepath.Join(d.state, "jobs")
	if entries, err := os.ReadDir(jdir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(jdir, e.Name(), "job.json")
			if b, err := os.ReadFile(p); err == nil && !json.Valid(b) {
				return fmt.Errorf("job record %s is not valid JSON", e.Name())
			}
		}
	}
	dispDir := d.dispositionsRoot()
	if commits, err := os.ReadDir(dispDir); err == nil {
		for _, ce := range commits {
			if !ce.IsDir() {
				continue
			}
			files, err := os.ReadDir(filepath.Join(dispDir, ce.Name()))
			if err != nil {
				continue
			}
			for _, fe := range files {
				if fe.IsDir() || !strings.HasSuffix(fe.Name(), ".json") {
					continue
				}
				b, err := os.ReadFile(filepath.Join(dispDir, ce.Name(), fe.Name()))
				if err != nil {
					if os.IsNotExist(err) {
						continue
					}
					return fmt.Errorf("producer disposition %s/%s is unreadable: %v", ce.Name(), fe.Name(), err)
				}
				if !json.Valid(b) {
					return fmt.Errorf("producer disposition %s/%s is not valid JSON", ce.Name(), fe.Name())
				}
			}
		}
	}
	return nil
}

// reset removes every repository, pipeline, and job along with all
// statistics state, and is idempotent: afterwards listings of repos,
// pipelines, and jobs are all empty and names are reusable. It cancels
// in-flight work and wipes the entire state directory — including stats
// and datum records — leaving no leftover statistics metadata to collide
// with a recreated stats-enabled pipeline. The reset path must never
// assume any particular metadata record exists: it completes no matter
// which subset of records is missing. Corrupted metadata aborts the reset
// instead of being wiped around: removing the corrupt record restores the
// reset path.
func (d *daemon) reset() error {
	if err := d.checkMetadata(); err != nil {
		return fmt.Errorf("reset aborted: corrupted metadata (%w)", err)
	}
	// stop cron tickers first: a tick landing after the repos/ sweep would
	// write a commit into a freshly recreated repo and resurrect state
	// (a runaway pipeline must not survive its own reset).
	d.stopAllCronTickers()
	// cancel in-flight work so no goroutine writes into removed state
	d.jobsMu.Lock()
	var ids []string
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	for _, id := range ids {
		_ = d.jobCancellation().Cancel(id)
	}
	// The whole state dir goes (repos, pipelines, jobs, logs, dedup, spout
	// markers, trigger ledgers, secrets, transactions, backfills, caches,
	// ...) except roots the state ownership registry declares ResetPreserve.
	preserve := map[string]bool{}
	for _, e := range stateinventory.All() {
		if e.Reset.Behavior == stateinventory.ResetPreserve {
			preserve[e.Name] = true
		}
	}
	entries, err := os.ReadDir(d.state)
	if err == nil {
		for _, dirEntry := range entries {
			name := dirEntry.Name()
			if preserve[name] {
				continue
			}
			os.RemoveAll(filepath.Join(d.state, name))
		}
	}
	if err := os.MkdirAll(filepath.Join(d.state, stateinventory.RootRepos), 0o755); err != nil {
		return err
	}
	// every job record is gone; a queued job cancelled above may have lost
	// the race to write its terminal record before the wipe
	d.activeJobs().Clear()
	d.outputJobs().Clear()
	d.pipelineSubs().Clear()
	d.clearPipelineInputIndex()
	d.jobIndex().Clear()
	d.clearProvenanceIndex()
	// the spec repository is internal and recreated empty
	return d.store.CreateRepo("spec")
}
