// Package dataset derives read-only reports from stored revisions.
package dataset

import (
	"fmt"
	"strings"

	"sandman/client"
	"sandman/internal/apierr"
	"sandman/internal/revision"
	"sandman/internal/store"
)

// Reader resolves repository references and reads their file views.
type Reader struct{ Store *store.Store }

func EffectiveBranch(branch string) string {
	if branch == "" {
		return store.DefaultBranch
	}
	return branch
}

// ResolveRevision resolves `repo@ref` with deterministic precedence:
// a commit-id ref must address that commit in the repo (never a phantom
// branch); otherwise an existing branch head wins; otherwise a tag named
// `<repo>@<ref>` (then `<ref>`) whose payload is a commit id in the repo
// resolves it. A tag payload that is not a commit id, or names a commit in
// another repo, is an explicit error rather than a silent fallback.
func (d Reader) ResolveRevision(repo, ref string) (revision.ResolvedRevision, error) {
	repo = strings.TrimSpace(repo)
	ref = strings.TrimSpace(ref)
	if repo == "" {
		return revision.ResolvedRevision{}, fmt.Errorf("repository is required")
	}
	if ref == "" {
		return revision.ResolvedRevision{}, fmt.Errorf("revision reference is required")
	}
	if !store.ValidName(repo) {
		return revision.ResolvedRevision{}, fmt.Errorf("invalid repo name %q", repo)
	}
	if _, err := d.Store.BranchRefs(repo); err != nil {
		return revision.ResolvedRevision{}, err
	}
	if store.IsCommitID(ref) {
		rec, err := d.Store.LoadCommit(repo, ref)
		if err != nil {
			return revision.ResolvedRevision{}, apierr.NotFound("commit %q not found in repo %q", ref, repo)
		}
		return revision.ResolvedRevision{
			Ref: client.DatasetRevisionRef{
				Repo: repo, Ref: ref, Kind: "commit", Commit: rec.ID,
				Branch: EffectiveBranch(rec.Branch),
			},
			Rec: rec,
		}, nil
	}
	if head, err := d.Store.BranchHead(repo, ref); err == nil && head != "" {
		rec, lerr := d.Store.LoadCommit(repo, head)
		if lerr != nil {
			return revision.ResolvedRevision{}, apierr.Internal("branch %q head commit %q could not be read", ref, head)
		}
		return revision.ResolvedRevision{
			Ref: client.DatasetRevisionRef{
				Repo: repo, Ref: ref, Kind: "branch", Commit: rec.ID,
				Branch: ref,
			},
			Rec: rec,
		}, nil
	}
	for _, tag := range []string{repo + "@" + ref, ref} {
		data, terr := d.Store.GetTag(tag)
		if terr != nil {
			continue
		}
		payload := strings.TrimSpace(string(data))
		if !store.IsCommitID(payload) {
			return revision.ResolvedRevision{}, fmt.Errorf("tag %q does not reference a commit in repo %q: tag payload must be a commit id", tag, repo)
		}
		rec, lerr := d.Store.LoadCommit(repo, payload)
		if lerr != nil {
			return revision.ResolvedRevision{}, apierr.NotFound("tag %q references commit %q which is not in repo %q", tag, payload, repo)
		}
		return revision.ResolvedRevision{
			Ref: client.DatasetRevisionRef{
				Repo: repo, Ref: ref, Kind: "tag", Commit: rec.ID,
				Branch: EffectiveBranch(rec.Branch), Tag: tag,
			},
			Rec: rec,
		}, nil
	}
	return revision.ResolvedRevision{}, apierr.NotFound("revision %q not found in repo %q (no commit id, branch, or tag resolves it)", ref, repo)
}
