package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/replication"
	"sandman/internal/retention"
	"sandman/internal/stateinventory"
)

// daemonJobSource adapts the rebuildable job index and live registry to the
// retention package's narrow JobSource surface.
type daemonJobSource struct{ d *daemon }

func (s daemonJobSource) Prepare() error { return s.d.ensureJobIndex() }

func (s daemonJobSource) Batch(after string, limit int) ([]client.Job, string, error) {
	return s.d.jobIndexBatch(after, limit)
}

func (s daemonJobSource) Lookup(id string) (client.Job, bool, error) {
	if err := s.d.ensureJobIndex(); err != nil {
		return client.Job{}, false, err
	}
	st := s.d.ops()
	idx := &st.idx
	idx.mu.RLock()
	j, ok := idx.entries[id]
	idx.mu.RUnlock()
	return j, ok, nil
}

func (s daemonJobSource) Live(id string) bool { return s.d.jobIsLive(id) }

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

func (d *daemon) retentionPolicy() retention.Policy {
	return retention.Policy{
		JobScratch: d.jobRetention,
		JobViews:   d.jobViewRetention,
		Logs:       d.logConfig().Retention,
		Deliveries: deliveryRetentionFromEnv(),
	}
}

// retentionEngine wires the daemon's state, indexes, delivery journal, and
// live-safety counts into internal/retention. The package owns all selection
// and execution; the daemon only supplies views and per-daemon locks.
func (d *daemon) retentionEngine() *retention.Engine {
	s := d.ops()
	base := d.retentionPolicy()
	eng := &retention.Engine{
		StateDir:          d.state,
		Policy:            base,
		Jobs:              daemonJobSource{d: d},
		Deliveries:        d.runtime().deliveryStore,
		ActiveJobs:        d.activeJobCount,
		PendingDeliveries: d.pendingDeliveryCount,
		References:        d.retentionReferences,
		BlobGCGuard:       d.blobGCGuard,
		RetentionMu:       &d.retentionMu,
		SweepMu:           &s.sweepMu,
		Logf:              log.Printf,
	}
	// Environment declarations only tighten an already-enabled daemon
	// ceiling. Legacy explicit older-than calls with base retention disabled
	// keep their exact base behavior.
	if base.JobScratch > 0 || base.JobViews > 0 || base.Logs > 0 {
		eng.JobPolicy = d.retentionPolicyForJob
	}
	if base.Deliveries > 0 {
		eng.DeliveryPolicy = d.retentionPolicyForDelivery
	}
	return eng
}

func (d *daemon) blobGCGuard() error {
	if j, ok, err := d.jobIndexFindState(stateRunning, stateQueued); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("cannot collect garbage while job %s (pipeline %s) is running", j.ID, j.Pipeline)
	}
	return nil
}

// retentionReferences gathers the durable reference snapshot used by
// retention/blob safety, GC planning, and storage reclaimable accounting.
func (d *daemon) retentionReferences() (retention.ReferencesInput, error) {
	repoNames, commitsByRepo, err := d.readStorageRepoCommits()
	if err != nil {
		return retention.ReferencesInput{}, err
	}
	return d.retentionReferencesFrom(repoNames, commitsByRepo), nil
}

func (d *daemon) retentionReferencesFrom(repoNames []string, commitsByRepo map[string][]*storageCommitAttr) retention.ReferencesInput {
	var in retention.ReferencesInput
	for _, repo := range repoNames {
		for _, c := range commitsByRepo[repo] {
			in.Commits = append(in.Commits, retention.CommitRef{
				ID:          c.ID,
				Repo:        c.Repo,
				Branch:      c.Branch,
				ParentID:    c.ParentID,
				Description: c.Description,
				CreatedAt:   c.CreatedAt,
				Finished:    c.Finished,
				SHAs:        c.shas(),
			})
		}
	}

	// Branch heads: every ref file, walking commit ancestry later.
	for _, repo := range repoNames {
		refsDir := filepath.Join(d.state, stateinventory.RootRepos, repo, "refs")
		entries, err := os.ReadDir(refsDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(refsDir, e.Name()))
			if err != nil {
				continue
			}
			head := strings.TrimSpace(string(b))
			if head == "" {
				continue
			}
			in.BranchHeads = append(in.BranchHeads, retention.BranchHead{Repo: repo, Head: head})
		}
	}

	// Tags hold references too.
	if tagEntries, err := os.ReadDir(filepath.Join(d.state, stateinventory.RootTags)); err == nil {
		for _, e := range tagEntries {
			if e.IsDir() {
				continue
			}
			b, err := os.ReadFile(filepath.Join(d.state, stateinventory.RootTags, e.Name()))
			if err != nil {
				continue
			}
			if sha := strings.TrimSpace(string(b)); sha != "" {
				in.Tags = append(in.Tags, sha)
			}
		}
	}

	pipelines := d.readStoragePipelines()
	for _, name := range sortedMapKeys(pipelines) {
		in.Pipelines = append(in.Pipelines, retention.PipelineRef{
			Name:       name,
			SpecCommit: pipelines[name].specCommit,
		})
	}

	// Recovery operation journals.
	for _, rec := range d.allOperationJournals() {
		in.Journals = append(in.Journals, retention.JournalRef{
			CommitID:  rec.CommitID,
			Repo:      rec.Repo,
			PrevHead:  rec.PrevHead,
			Pipelines: rec.Pipelines,
		})
	}
	// Transaction finish journals.
	if txDirs, err := os.ReadDir(filepath.Join(d.state, stateinventory.RootTransactions)); err == nil {
		for _, td := range txDirs {
			if !td.IsDir() {
				continue
			}
			jp := filepath.Join(d.state, stateinventory.RootTransactions, td.Name(), txJournalName)
			b, err := os.ReadFile(jp)
			if err != nil {
				continue
			}
			var j txJournal
			if json.Unmarshal(b, &j) != nil {
				continue
			}
			ref := retention.JournalRef{}
			for _, op := range j.Ops {
				if op != nil && op.SpecCommit != "" {
					ref.SpecCommits = append(ref.SpecCommits, op.SpecCommit)
				}
			}
			in.Journals = append(in.Journals, ref)
		}
	}

	// Pending deliveries: unresolved commit deliveries and trigger pending
	// publication intents (matched by the commit description they stamp).
	for _, rec := range d.readOnlyUnresolvedCommitDeliveries() {
		in.PendingDeliveries = append(in.PendingDeliveries, retention.DeliveryRef{
			Repo:     rec.Repo,
			CommitID: rec.CommitID,
		})
	}
	if triggerRecs, err := d.allTriggerDeliveriesChecked(); err == nil {
		for _, rec := range triggerRecs {
			in.PendingDeliveries = append(in.PendingDeliveries, retention.DeliveryRef{
				Repo:        rec.Repo,
				Description: triggerDeliveryDescription(rec.ID),
			})
		}
	}
	in.JobEvidence, in.JobEvidenceUnavailable = retention.ReadJobEvidenceReferences(d.state)
	in.Dispositions, in.DispositionUnavailable = retention.ReadDispositionEvidenceReferences(d.state)
	if d.state != "" {
		in.ReplicationBlobs = replication.ReferencedBlobSHAs(d.state, time.Now())
	}
	return in
}

// retentionPlan is read-only: it computes what configured age policies would
// remove, while leaving active jobs, pending/retryable deliveries, open
// commits, and referenced blobs untouched.
func (d *daemon) retentionPlan(now time.Time) (client.RetentionPlan, error) {
	return d.retentionEngine().Plan(now)
}

// applyRetention is the separately gated destructive path. The caller must
// pass confirm=true; dry-run callers use retentionPlan instead.
func (d *daemon) applyRetention(confirm bool, now time.Time) (client.RetentionApplyResult, error) {
	return d.retentionEngine().Apply(confirm, now)
}

// gcPlan builds the read-only reclaim plan for sandman gc --dry-run. The
// package owns reachability, candidate selection, and deterministic ordering;
// the daemon supplies the read-only job snapshot and reference records.
func (d *daemon) gcPlan(now time.Time) (client.GCPlan, error) {
	repoNames, commitsByRepo, err := d.readStorageRepoCommits()
	if err != nil {
		return client.GCPlan{}, fmt.Errorf("gc plan: %w", err)
	}
	refs := d.retentionReferencesFrom(repoNames, commitsByRepo)
	jobIndex, jobIndexOK := d.readOnlyJobIndex()
	var jobs []client.Job
	if jobIndexOK {
		ids := make([]string, 0, len(jobIndex))
		for id := range jobIndex {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			jobs = append(jobs, jobIndex[id])
		}
	}
	plan, err := retention.PlanGC(retention.GCInput{
		StateDir:      d.state,
		Now:           now,
		Policy:        retention.Policy{JobScratch: d.jobRetention, JobViews: d.jobViewRetention},
		Jobs:          jobs,
		JobIndexKnown: jobIndexOK,
		Live:          d.jobIsLive,
		ActiveJobs:    d.activeJobCount(),
		References:    refs,
	})
	if err != nil {
		return plan, fmt.Errorf("gc plan: %w", err)
	}
	if d.store != nil {
		managed := d.store.ManagedCommitSummary()
		plan.ManagedCommits = managed.Total
		plan.OpenManagedCommits = managed.Open
		plan.AbandonedCommits = managed.Abandoned
		plan.RetainedCommits = managed.Retained
		plan.DiscardedCommits = managed.Discarded
		if managed.Abandoned > 0 {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"%d abandoned managed output commit(s) are retained non-destructively and protected by commit-record reachability",
				managed.Abandoned))
		}
	}
	return plan, nil
}
