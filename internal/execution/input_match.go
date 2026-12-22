package execution

import "sandman/client"

// Consumes reports whether any input side subscribes to the (repo, branch)
// pair — the trigger condition for a commit. Cross and union branches are
// walked recursively, so a union of crosses still triggers on its members'
// repos. The traversal matches the execution leaf order: nested cross/union
// members are container sides rather than direct repo subscriptions.
func Consumes(in *client.Input, repo, branch string) bool {
	for _, s := range client.InputSides(in) {
		if s.Repo != "" {
			if s.Repo == repo && client.InputBranch(s) == branch {
				return true
			}
			continue
		}
		if len(s.Cross) > 0 || len(s.Union) > 0 {
			if Consumes(&s, repo, branch) {
				return true
			}
		}
	}
	return false
}

// ConsumesRepo reports whether any input side reads from repo. Nested
// cross/union sides are walked recursively.
func ConsumesRepo(in *client.Input, repo string) bool {
	for _, s := range client.InputSides(in) {
		if s.Repo == repo {
			return true
		}
		if s.Repo == "" && (len(s.Cross) > 0 || len(s.Union) > 0) && ConsumesRepo(&s, repo) {
			return true
		}
	}
	return false
}

// HeadLookup resolves the finished head commit ID of a watched repo/branch,
// returning "" when the branch has no finished head. The daemon supplies the
// lookup so this package stays independent of store and daemon state.
type HeadLookup func(repo, branch string) string

// PairHeads resolves the current finished head of every input leaf, in
// declaration order, with the leaf's watched repo/branch identity (not the
// commit record's original branch). A leaf with no finished head yields a
// zero commit — its contribution to the cross is no datums.
func PairHeads(in *client.Input, head HeadLookup) []client.Commit {
	leaves := InputLeaves(in)
	heads := make([]client.Commit, len(leaves))
	for i, l := range leaves {
		if l.Input.Repo == "" {
			continue
		}
		branch := client.InputBranch(l.Input)
		if id := head(l.Input.Repo, branch); id != "" {
			heads[i] = client.Commit{ID: id, Repo: l.Input.Repo, Branch: branch}
		}
	}
	return heads
}

// PairHeadsForCommit resolves the input pairing for a trigger fired by cm:
// every leaf that consumes cm's (repo, branch) contributes cm itself — the
// revision whose finish fired the trigger — instead of the branch's current
// finished head, which may have advanced to a newer revision while the
// trigger was pending. Every other leaf uses its current finished head,
// exactly as PairHeads does. Nested members are walked recursively, and
// each head carries the leaf's watched branch identity.
func PairHeadsForCommit(in *client.Input, cm client.Commit, head HeadLookup) []client.Commit {
	leaves := InputLeaves(in)
	heads := make([]client.Commit, len(leaves))
	for i, l := range leaves {
		if l.Input.Repo == "" {
			continue
		}
		branch := client.InputBranch(l.Input)
		if l.Input.Repo == cm.Repo && branch == cm.Branch {
			heads[i] = client.Commit{ID: cm.ID, Repo: l.Input.Repo, Branch: branch}
			continue
		}
		if id := head(l.Input.Repo, branch); id != "" {
			heads[i] = client.Commit{ID: id, Repo: l.Input.Repo, Branch: branch}
		}
	}
	return heads
}
