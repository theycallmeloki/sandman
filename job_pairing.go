package main

// Input pairing and subscription wrappers: daemon lookup adapters over the
// pure pairing/subscription rules in internal/execution.

import (
	"sandman/client"
	"sandman/internal/execution"
)

// finishedHead returns the branch's finished head commit, or the zero
// Commit when the branch has none or its head is unfinished — the empty
// contribution in input pairings (pairHeads) and the no-view case in
// input enumeration. The shared query shape: headCommitRec + Finished
// check.
func (d *daemon) finishedHead(repo, branch string) client.Commit {
	if h, err := d.store.HeadCommitRec(repo, branch); err == nil && h.Finished {
		return h
	}
	return client.Commit{}
}

func (d *daemon) finishedHeadID(repo, branch string) string {
	return d.finishedHead(repo, branch).ID
}

// pairHeads resolves the current finished head of every input leaf, in
// declaration order, with the leaf's watched repo/branch identity (not the
// commit record's original branch). A leaf with no finished head yields a
// zero commit — its contribution to the cross is no datums.
func (d *daemon) pairHeads(in *client.Input) []client.Commit {
	return execution.PairHeads(in, d.finishedHeadID)
}

// pairHeadsForCommit resolves the input pairing for a trigger fired by cm:
// every leaf that consumes cm's (repo, branch) contributes cm itself — the
// revision whose finish fired the trigger — instead of the branch's
// current finished head, which may have advanced to a newer revision while
// the trigger was pending. Every other leaf uses its current finished
// head, exactly as pairHeads does. Nested cross and union sides are walked
// recursively, so a nested member that consumes cm anchors the pairing
// just as a direct side does. Each head carries the leaf's watched branch
// identity, so a retargeted commit (origin branch staging, watched branch
// production) still binds the production side to the exact commit.
func (d *daemon) pairHeadsForCommit(in *client.Input, cm client.Commit) []client.Commit {
	return execution.PairHeadsForCommit(in, cm, d.finishedHeadID)
}

// pipelineConsumes reports whether any input side subscribes to the
// (repo, branch) pair — the trigger condition for a commit. Union and
// cross branches are walked recursively, so a union of crosses still
// triggers on its members' repos.
func pipelineConsumes(in *client.Input, repo, branch string) bool {
	return execution.Consumes(in, repo, branch)
}

// inputConsumesRepo reports whether any input side reads from repo.
func inputConsumesRepo(in *client.Input, repo string) bool {
	return execution.ConsumesRepo(in, repo)
}
