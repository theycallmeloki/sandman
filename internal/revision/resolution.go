package revision

import (
	"sandman/client"
	"sandman/internal/store"
)

// ResolvedRevision is one resolved comparison revision reference together
// with its authoritative commit record.
type ResolvedRevision struct {
	Ref client.DatasetRevisionRef
	Rec *store.CommitRec
}

// BaseResolution is the base reference resolved for a head revision.
type BaseResolution struct {
	Ref     client.DatasetRevisionRef
	HasBase bool
	Source  string
}

// Resolver is the narrow daemon port for revision resolution. Precedence and
// storage rules stay authoritative in the daemon implementation.
type Resolver interface {
	ResolveRevision(repo, ref string) (ResolvedRevision, error)
	ResolveBase(head ResolvedRevision, baseRaw string) (BaseResolution, error)
	LoadCommit(repo, commit string) (*store.CommitRec, error)
}

// ResolvedPair is the head/base resolution used by one comparison.
type ResolvedPair struct {
	Head       ResolvedRevision
	Base       *ResolvedRevision
	BaseSource string
}

// ResolvePair resolves the head revision, then its explicit or parent base,
// and loads the base commit record. When no base resolves, BaseSource is
// pinned to "none" rather than leaking the attempted derivation source.
func ResolvePair(resolver Resolver, repo, ref, baseRaw string) (ResolvedPair, error) {
	head, err := resolver.ResolveRevision(repo, ref)
	if err != nil {
		return ResolvedPair{}, err
	}
	baseRes, err := resolver.ResolveBase(head, baseRaw)
	if err != nil {
		return ResolvedPair{}, err
	}
	out := ResolvedPair{Head: head, BaseSource: "none"}
	if baseRes.HasBase {
		rec, lerr := resolver.LoadCommit(head.Ref.Repo, baseRes.Ref.Commit)
		if lerr != nil {
			return ResolvedPair{}, lerr
		}
		out.Base = &ResolvedRevision{Ref: baseRes.Ref, Rec: rec}
		out.BaseSource = baseRes.Source
	}
	return out, nil
}
