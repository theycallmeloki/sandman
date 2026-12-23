package main

// Job completion and publication linearization: commit-and-trigger tail,
// per-repository output locking, linear output finish, and derivation
// provenance expansion.

import (
	"errors"
	"sync"

	"sandman/client"
	"sandman/internal/store"
)

// jobCompletionService is the narrow commit-completion boundary: the shared
// commit-and-trigger tail, per-repository output linearization lock, linear
// output finish, and derivation provenance expansion. The production adapter
// preserves the existing publication primitive and provenance rules.
type jobCompletionService interface {
	CommitRevision(repo, branch string, write func(commitID string) bool, provenance []string) bool
	RepoLock(repo string) *sync.Mutex
	FinishLinear(repo, branch, commitID string, empty bool, provenance []string) (client.Commit, error)
	ProvenanceFor(inputs []string) []string
}

// daemonJobCompletion is the production adapter over the daemon's existing
// completion helpers.
type daemonJobCompletion struct{ d *daemon }

func (c daemonJobCompletion) CommitRevision(repo, branch string, write func(commitID string) bool, provenance []string) bool {
	return c.d.commitRevision(repo, branch, write, provenance)
}

func (c daemonJobCompletion) RepoLock(repo string) *sync.Mutex { return c.d.repoLock(repo) }

func (c daemonJobCompletion) FinishLinear(repo, branch, commitID string, empty bool, provenance []string) (client.Commit, error) {
	return c.d.finishLinear(repo, branch, commitID, empty, provenance)
}

func (c daemonJobCompletion) ProvenanceFor(inputs []string) []string {
	return c.d.provenanceFor(inputs)
}

// jobCompletion returns the daemon's production completion service.
func (d *daemon) jobCompletion() jobCompletionService {
	return daemonJobCompletion{d: d}
}

// commitRevision writes and finishes one revision and triggers the
// pipelines that consume it — the shared tail of every commit-and-trigger
// path (cron tick, size-trigger fire, spout cycle, git push). The writer
// fills the commit's tree and reports whether the revision is complete:
// false abandons the commit (no finish, no trigger), so a caller can
// refuse to publish a partial revision. finishCommit and the consumer
// trigger are one step so no caller can produce a finished commit that
// never triggers.
//
// Provenance (optional — the spout's epoch anchor) is part of the revision,
// not an annotation applied to it afterwards: it is supplied to the store's
// finalization, which saves the record and advances the head in one
// operation, so any consumer that can see the finished commit can already
// see its provenance. A separate write after the finish left a window in
// which a finished commit was readable with no provenance — and, because
// that write's error was swallowed, a permanently unanchored commit on any
// store hiccup. Observed on CI as one spout commit of an epoch reporting
// provenance = [] while its siblings carried the epoch's spec commit
// (TestSpoutEpochsAndMarker/provenance_epochs_across_updates).
func (d *daemon) commitRevision(repo, branch string, write func(commitID string) bool, provenance []string) bool {
	pub := &commitPublication{
		Repo:       repo,
		Branch:     branch,
		Provenance: provenance,
		Notify:     true,
	}
	if write != nil {
		pub.Write = func(commitID string) error {
			if !write(commitID) {
				return errPublicationAbandoned
			}
			return nil
		}
	}
	_, err := d.publishCommit(pub)
	return err == nil
}

// repoLock serializes each repository's output-commit write phase. Output
// commits are opened at job start (their id goes into the job's
// environment); concurrent jobs of one repository would otherwise parent
// against the same stale head and the last finisher would orphan the other
// off the branch. Under the lock the open commit is re-parented to the
// current head, so the branch stays linear whatever order the jobs finish.
func (d *daemon) repoLock(repo string) *sync.Mutex {
	rt := d.runtime()
	rt.repoLocksMu.Lock()
	defer rt.repoLocksMu.Unlock()
	m, ok := rt.repoLocks[repo]
	if !ok {
		m = &sync.Mutex{}
		rt.repoLocks[repo] = m
	}
	return m
}

// finishLinear closes an output commit onto its branch's current head:
// re-parent while the recorded parent is not the head, then finish. A
// stale-head refusal means a writer outside this pipeline advanced the
// branch between the re-parent and the finish; the commit is still open,
// so the loop re-parents onto the new head and retries. The bound keeps a
// pathological writer storm finite; the pipeline's own jobs cannot
// trigger it because they serialize on the same repo lock.
func (d *daemon) finishLinear(repo, branch, commitID string, empty bool, provenance []string) (client.Commit, error) {
	const attempts = 8
	var lastErr error
	for range attempts {
		rec, err := d.store.LoadCommitByID(commitID)
		if err != nil {
			return client.Commit{}, err
		}
		if head := d.store.HeadCommit(repo, branch); head != "" && head != rec.ParentID {
			if err := d.store.Reparent(commitID, head); err != nil {
				return client.Commit{}, err
			}
		}
		fin, err := d.store.FinishCommitWithProvenance(commitID, "", empty, provenance)
		if err == nil {
			return fin, nil
		}
		if !errors.Is(err, store.ErrStaleHead) {
			return client.Commit{}, err
		}
		lastErr = err
	}
	return client.Commit{}, lastErr
}

// provenanceFor expands a job's input commits into the derivation recorded
// on its output commit: each input and, transitively, the provenance those
// commits already carry. The recorded provenance makes spout epochs and
// spec-commit subvenance observable: a downstream commit's recorded
// provenance includes its upstream spout commit AND that spout's
// specification commit, so the spec commit's subvenants are exactly the
// spout output and the downstream output. The result is the value handed
// to the store's finalization; nothing is saved here.
func (d *daemon) provenanceFor(inputs []string) []string {
	seen := map[string]bool{}
	var prov []string
	var expand func(id string)
	expand = func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		prov = append(prov, id)
		if cm, err := d.store.LoadCommitByID(id); err == nil {
			for _, p := range cm.Provenance {
				expand(p)
			}
		}
	}
	for _, in := range inputs {
		expand(in)
	}
	return prov
}
