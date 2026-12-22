package jobs

import (
	"errors"

	"sandman/client"
)

// OutputStore is the store surface terminal output completion needs.
// *store.Store satisfies it.
type OutputStore interface {
	StartCommit(repo, branch, description string) (client.Commit, error)
	AddFilesFromDir(commitID, dir string) error
	TombstoneRemoved(commitID, dir string) error
}

// Publication is one terminal output publication handed to the daemon's
// shared publication primitive. The package owns the terminal policy
// (linear output, repo lock, notification suppression, provenance, output
// upload/tombstone all-or-nothing) and the primitive owns the durable
// journal/head/notify order.
type Publication struct {
	Repo       string
	Branch     string
	Provenance []string
	Open       client.Commit
	Empty      bool
	Linear     bool
	LockRepo   bool
	Notify     bool
	Prepare    func(commitID string) error
	// BeforeFinish runs after Prepare (upload/tombstone) and before the
	// shared publication primitive finishes the revision, so durable
	// producer evidence can be sealed before the revision is visible.
	BeforeFinish func(commitID string, empty bool) error
	AfterPublish func(cm client.Commit, err error)
}

// Publisher is the daemon's shared publication primitive adapted to this
// package.
type Publisher interface {
	Publish(pub *Publication) (client.Commit, error)
}

// Output is a terminal job output revision: the open commit, optional
// staged output directory, provenance, and whether its delivery is a
// downstream processing wave.
type Output struct {
	Repo       string
	Branch     string
	Provenance []string
	Open       client.Commit
	Dir        string
	Empty      bool
	Killed     bool
	Manual     bool
	// BeforePublish runs after Prepare and before the revision becomes
	// visible, with any upload/tombstone failure observed by Prepare.
	BeforePublish func(commitID string, empty bool, publishErr error) error
	// After runs after the revision is durable (and its repo lock released)
	// but before downstream notification, so post-publication failures
	// (statistics, egress, terminal recording) are visible to consumers.
	After func(client.Commit, error)
}

// Completer publishes terminal output revisions through the shared
// publication primitive and records publication failures on the job
// record.
type Completer struct {
	Store     OutputStore
	Publisher Publisher
	Logf      func(format string, args ...any)
}

// Publish completes one terminal output revision. A failed upload or
// tombstone closes the revision empty (all-or-nothing) and is returned as
// the publication error; provenance is stamped either way. Killed and
// manual outputs publish (the DAG stays continuous) but suppress
// downstream notification.
func (c *Completer) Publish(out Output) (client.Commit, error) {
	if c == nil || c.Publisher == nil {
		return out.Open, errors.New("jobs: no publisher")
	}
	var uploadErr error
	pub := &Publication{
		Repo:       out.Repo,
		Branch:     out.Branch,
		Provenance: out.Provenance,
		Open:       out.Open,
		Empty:      out.Empty,
		Linear:     true,
		LockRepo:   true,
		Notify:     !out.Killed && !out.Manual,
	}
	pub.Prepare = func(commitID string) error {
		if pub.Empty {
			return nil
		}
		if err := c.Store.AddFilesFromDir(commitID, out.Dir); err != nil {
			// all-or-nothing: a failed upload closes the commit empty;
			// the error still settles the job as failed.
			pub.Empty = true
			uploadErr = err
			return nil
		}
		// deletions propagate to the output revision: paths that were in
		// the parent's view and are gone from this output are tombstoned.
		// A tombstone write failure is an output-assembly failure: close the
		// revision empty and settle the job failed with the error.
		if err := c.Store.TombstoneRemoved(commitID, out.Dir); err != nil {
			pub.Empty = true
			uploadErr = err
		}
		return nil
	}
	if out.BeforePublish != nil {
		pub.BeforeFinish = func(commitID string, empty bool) error {
			return out.BeforePublish(commitID, empty, uploadErr)
		}
	}
	pub.AfterPublish = func(fin client.Commit, finishErr error) {
		if out.After == nil {
			return
		}
		if uploadErr != nil {
			finishErr = uploadErr
		}
		out.After(fin, finishErr)
	}
	fin, err := c.Publisher.Publish(pub)
	if fin.ID == "" {
		// The terminal revision is the commit the caller opened; its
		// provenance was finalized with it even when the finish failed.
		fin = out.Open
	}
	if uploadErr != nil {
		return fin, uploadErr
	}
	return fin, err
}

// PublishAndRecord publishes a terminal output revision and, when
// publication fails, records the failure on the terminal job record
// (unless the job was killed). A persistence failure of that failure record
// is logged with job context; the caller's persist callback already records
// the pipeline failure.
func (c *Completer) PublishAndRecord(rec *Recorder, out Output) client.Commit {
	fin, err := c.Publish(out)
	if err != nil {
		if perr := rec.PublishFailure(err, "terminal publish failure"); perr != nil && !errors.Is(perr, ErrAlreadyTerminal) {
			if c.Logf != nil {
				c.Logf("job %s: terminal publish failure persistence: %v", rec.Rec.JobID(), perr)
			}
		}
	}
	return fin
}
