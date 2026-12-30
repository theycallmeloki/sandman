// Package evidence resolves and verifies stored revisions for promotion and rollback plans.
package evidence

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"sandman/client"
	"sandman/internal/apierr"
	"sandman/internal/promotion"
	"sandman/internal/store"
)

// Reader inspects stored commits and blobs without moving refs.
type Reader struct{ Store *store.Store }

// Error preserves the public promotion failure code and its evidence gaps.
type Error struct {
	Status  int
	Code    string
	Message string
	Details []client.PromotionGap
}

func (e *Error) Error() string { return e.Message }

func failure(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// Destination identifies the finished head observed during planning.
type Destination struct {
	Repo, Branch, Ref string
	Head              *store.CommitRec
}

type Source struct {
	Rec    *store.CommitRec
	Ref    string
	Branch string // ref branch; empty for explicit commit or tag refs
}

func (d Reader) repoExists(repo string) (bool, *Error) {
	_, err := d.Store.BranchRefs(repo)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, apierr.ErrNotFound) {
		return false, nil
	}
	return false, failure(500, "internal_error", "inspect repo %q: %v", repo, err)
}

func (d Reader) ResolveSource(ref promotion.SourceRef) (Source, *Error) {
	if ref.ExplicitCommit {
		if ref.Repo != "" {
			exists, apiErr := d.repoExists(ref.Repo)
			if apiErr != nil {
				return Source{}, apiErr
			}
			if !exists {
				return Source{}, failure(404, "source_not_found", "source repository %q not found", ref.Repo)
			}
			rec, err := d.Store.LoadCommit(ref.Repo, ref.Ref)
			if err != nil {
				return Source{}, failure(404, "source_not_found", "source commit %q not found in repo %q", ref.Ref, ref.Repo)
			}
			if !rec.Finished {
				return Source{}, failure(409, "source_unfinished", "source commit %q is not finished", rec.ID)
			}
			return Source{
				Rec: rec,
				Ref: ref.Repo + "@" + ref.Ref,
			}, nil
		}
		rec, err := d.Store.LoadCommitByID(ref.Ref)
		if err != nil {
			return Source{}, failure(404, "source_not_found", "source commit %q not found", ref.Ref)
		}
		if !store.ValidName(rec.Repo) || rec.Repo == "spec" {
			return Source{}, failure(400, "invalid_source_ref", "source commit %q is in an internal repository", ref.Ref)
		}
		if !rec.Finished {
			return Source{}, failure(409, "source_unfinished", "source commit %q is not finished", rec.ID)
		}
		return Source{
			Rec: rec,
			Ref: rec.Repo + "@" + rec.ID,
		}, nil
	}

	exists, apiErr := d.repoExists(ref.Repo)
	if apiErr != nil {
		return Source{}, apiErr
	}
	if !exists {
		return Source{}, failure(404, "source_not_found", "source repository %q not found", ref.Repo)
	}
	if head, err := d.Store.BranchHead(ref.Repo, ref.Ref); err == nil && head != "" {
		rec, lerr := d.Store.LoadCommit(ref.Repo, head)
		if lerr != nil {
			return Source{}, failure(404, "source_not_found", "source branch %q head commit %q not found", ref.Ref, head)
		}
		if !rec.Finished {
			return Source{}, failure(409, "source_unfinished", "source branch %q head commit %q is not finished", ref.Ref, rec.ID)
		}
		return Source{
			Rec:    rec,
			Ref:    ref.Repo + "@" + ref.Ref,
			Branch: ref.Ref,
		}, nil
	}
	for _, tag := range []string{ref.Repo + "@" + ref.Ref, ref.Ref} {
		data, err := d.Store.GetTag(tag)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) || errors.Is(err, apierr.ErrNotFound) || os.IsNotExist(err) {
				continue
			}
			// The tag ref exists but its payload blob is unreadable.
			if strings.Contains(err.Error(), "tag") {
				continue
			}
			return Source{}, failure(404, "source_not_found", "source tag %q is unreadable", tag)
		}
		payload := strings.TrimSpace(string(data))
		if !store.IsCommitID(payload) {
			return Source{}, failure(400, "invalid_source_ref", "tag %q does not reference a 16-hex commit id", tag)
		}
		rec, lerr := d.Store.LoadCommit(ref.Repo, payload)
		if lerr != nil {
			return Source{}, failure(404, "source_not_found", "tag %q references commit %q which is not in repo %q", tag, payload, ref.Repo)
		}
		if !rec.Finished {
			return Source{}, failure(409, "source_unfinished", "source commit %q is not finished", rec.ID)
		}
		return Source{
			Rec: rec,
			Ref: ref.Repo + "@" + ref.Ref,
		}, nil
	}
	return Source{}, failure(404, "source_not_found", "source revision %q not found in repo %q", ref.Ref, ref.Repo)
}

func (d Reader) ResolveDestination(ref promotion.DestinationRef, sourceRepo string) (Destination, *Error) {
	repo := ref.Repo
	if ref.Bare {
		if sourceRepo == "" {
			return Destination{}, failure(400, "invalid_destination_ref", "bare destination branch requires a source repository")
		}
		repo = sourceRepo
	}
	if !store.ValidName(repo) || repo == "spec" {
		return Destination{}, failure(400, "invalid_destination_ref", "invalid destination repository %q", repo)
	}
	branch := ref.Branch
	exists, apiErr := d.repoExists(repo)
	if apiErr != nil {
		return Destination{}, apiErr
	}
	if !exists {
		return Destination{}, failure(404, "destination_repo_not_found", "destination repository %q not found", repo)
	}
	head, err := d.Store.BranchHead(repo, branch)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, apierr.ErrNotFound) || os.IsNotExist(err) {
			return Destination{}, failure(404, "destination_branch_not_found", "destination branch %q not found in repo %q", branch, repo)
		}
		return Destination{}, failure(500, "internal_error", "inspect destination branch %q: %v", branch, err)
	}
	if head == "" {
		return Destination{}, failure(404, "destination_branch_not_found", "destination branch %q has no finished head", branch)
	}
	rec, err := d.Store.LoadCommit(repo, head)
	if err != nil || !rec.Finished {
		return Destination{}, failure(404, "destination_branch_not_found", "destination branch %q has no finished head", branch)
	}
	return Destination{Repo: repo, Branch: branch, Ref: repo + "@" + branch, Head: rec}, nil
}
