package store

// Commit and tag metadata helpers: decoding legacy commit records,
// projecting records to the wire form, summarizing managed lifecycle states,
// and the global tag name store. On-disk formats are unchanged.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

// loadCommit reads a commit record, converting the legacy supersede
// model (Files + Deleted) to the ordered-ops model on the way in: old
// records wrote child-wins, which the op model expresses as overwrites
// with the deletions applied first (matching the old resolveView order).
func (s *Store) LoadCommit(repo, id string) (*CommitRec, error) {
	b, err := os.ReadFile(s.CommitPath(repo, id))
	if err != nil {
		return nil, err
	}
	var rec CommitRec
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	if len(rec.Ops) == 0 && (len(rec.Files) > 0 || len(rec.Deleted) > 0) {
		for _, d := range rec.Deleted {
			rec.Ops = append(rec.Ops, fileOp{Path: d, Delete: true})
		}
		for _, f := range rec.Files {
			rec.Ops = append(rec.Ops, fileOp{Path: f.Path, SHA: f.SHA, Size: f.Size, Overwrite: true})
		}
		rec.Files = nil
		rec.Deleted = nil
	}
	return &rec, nil
}

func (rec *CommitRec) Commit() client.Commit {
	return client.Commit{
		ID:              rec.ID,
		Repo:            rec.Repo,
		Branch:          rec.Branch,
		Description:     rec.Description,
		Started:         rec.Started,
		CreatedAt:       rec.CreatedAt,
		Finished:        rec.Finished,
		Empty:           rec.Empty,
		ParentID:        rec.ParentID,
		Provenance:      rec.Provenance,
		Lifecycle:       rec.Lifecycle,
		LifecycleReason: rec.LifecycleReason,
		LifecycleAt:     rec.LifecycleAt,
		ManagedJobID:    rec.ManagedJobID,
		ManagedPipeline: rec.ManagedPipeline,
	}
}

func managedLifecycleLabel(rec *CommitRec) string {
	if rec.Lifecycle != "" {
		return rec.Lifecycle
	}
	if rec.Finished {
		return client.CommitLifecycleFinished
	}
	return client.CommitLifecycleOpen
}

// ManagedCommitSummary summarizes job-managed commit lifecycle states for
// non-destructive diagnostics.
type ManagedCommitSummary struct {
	Total     int            `json:"total"`
	Open      int            `json:"open"`
	Abandoned int            `json:"abandoned"`
	Retained  int            `json:"retained"`
	Discarded int            `json:"discarded"`
	Reasons   map[string]int `json:"reasons,omitempty"`
}

// ManagedCommitSummary scans all durable commit records and counts managed
// output commit lifecycle states and abandonment/retention reasons. It is
// read-only and never mutates commit history.
func (s *Store) ManagedCommitSummary() ManagedCommitSummary {
	return s.managedCommitSummary("")
}

// ManagedCommitSummaryForRepo is the read-only managed-commit lifecycle
// summary scoped to one repository, used by promotion diagnostics.
func (s *Store) ManagedCommitSummaryForRepo(repo string) ManagedCommitSummary {
	return s.managedCommitSummary(repo)
}

// ManagedCommitSummaryWithin is ManagedCommitSummary bounded by a deadline.
// complete is false when the deadline cut the scan short; callers must not
// present a partial summary as complete. The scan decodes only lifecycle
// fields, never the commit's file-op arrays.
func (s *Store) ManagedCommitSummaryWithin(deadline time.Time) (ManagedCommitSummary, bool) {
	return s.managedCommitSummaryWithin("", deadline)
}

func (s *Store) managedCommitSummary(repo string) ManagedCommitSummary {
	sum, _ := s.managedCommitSummaryWithin(repo, time.Time{})
	return sum
}

func (s *Store) managedCommitSummaryWithin(repo string, deadline time.Time) (ManagedCommitSummary, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sum := ManagedCommitSummary{Reasons: map[string]int{}}
	expired := func() bool {
		return !deadline.IsZero() && !time.Now().Before(deadline)
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return sum, true
	}
	for _, e := range entries {
		if expired() {
			return sum, false
		}
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if repo != "" && e.Name() != repo {
			continue
		}
		commits, err := os.ReadDir(filepath.Join(s.RepoDir(e.Name()), "commits"))
		if err != nil {
			continue
		}
		for _, ce := range commits {
			if expired() {
				return sum, false
			}
			if ce.IsDir() || !strings.HasSuffix(ce.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(s.RepoDir(e.Name()), "commits", ce.Name()))
			if err != nil {
				continue
			}
			var rec struct {
				Finished        bool   `json:"finished"`
				Lifecycle       string `json:"lifecycle,omitempty"`
				LifecycleReason string `json:"lifecycleReason,omitempty"`
				ManagedJobID    string `json:"managedJobId,omitempty"`
			}
			if err := json.Unmarshal(b, &rec); err != nil || rec.ManagedJobID == "" {
				continue
			}
			sum.Total++
			switch rec.Lifecycle {
			case client.CommitLifecycleAbandoned:
				sum.Abandoned++
			case client.CommitLifecycleRetained:
				sum.Retained++
			case client.CommitLifecycleDiscarded:
				sum.Discarded++
			default:
				if !rec.Finished {
					sum.Open++
				}
			}
			if rec.LifecycleReason != "" {
				sum.Reasons[rec.LifecycleReason]++
			}
		}
	}
	return sum, true
}

// ---- tags ----
//
// Tags are durable global names bound to file content: <state>/tags/<name>
// holds the sha of the tagged blob, which lives in the content-addressed
// object store. Listing a tag yields its reference; retrieval resolves it
// byte-for-byte.

type tagInfo struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
}

func (s *Store) TagPath(name string) string {
	return filepath.Join(filepath.Dir(s.dir), "tags", name)
}

// PutTag binds a durable global name to file content: the content's
// reference is stored under the tag name, and getting the tag returns the
// exact bytes. Listing enumerates every stored tag, each with a non-empty
// object reference. Tagged objects survive garbage collection — a tag holds
// a reference to its blob, so collection never reclaims reachable tagged
// data.
func (s *Store) PutTag(name string, data []byte) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid tag name %q", name)
	}
	// a tag is one file per name under tags/: on a case-insensitive
	// filesystem "V1" and "v1" are the same tag, and the second put would
	// silently retarget the first
	if err := CaseNameCollision("tag", filepath.Dir(s.TagPath(name)), name, ""); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sha, err := s.WriteBlob(data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.TagPath(name)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(s.TagPath(name), []byte(sha), 0o644)
}

func (s *Store) GetTag(name string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sha, err := os.ReadFile(s.TagPath(name))
	if err != nil {
		return nil, notFound("tag %q not found", name)
	}
	return s.ReadBlob(strings.TrimSpace(string(sha)))
}

// deleteTag removes the tag ref; the blob it pointed at becomes
// unreferenced and is reclaimed by the next GC (a tag holds a reference to
// its blob, so collection never reclaims reachable tagged data).
func (s *Store) DeleteTag(name string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid tag name %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.TagPath(name)
	if _, err := os.Stat(path); err != nil {
		return notFound("tag %q not found", name)
	}
	return os.Remove(path)
}

func (s *Store) ListTags() ([]tagInfo, error) {
	entries, err := os.ReadDir(filepath.Dir(s.dir) + "/tags")
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]tagInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ref, err := os.ReadFile(filepath.Join(filepath.Dir(s.dir), "tags", e.Name()))
		if err != nil {
			continue
		}
		out = append(out, tagInfo{Name: e.Name(), Ref: strings.TrimSpace(string(ref))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
