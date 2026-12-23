package revision

import (
	"errors"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

type fakeResolver struct {
	head       ResolvedRevision
	headErr    error
	base       BaseResolution
	baseErr    error
	commits    map[string]*store.CommitRec
	loadErr    error
	loadCalled bool
}

func (f *fakeResolver) ResolveRevision(repo, ref string) (ResolvedRevision, error) {
	return f.head, f.headErr
}

func (f *fakeResolver) ResolveBase(head ResolvedRevision, baseRaw string) (BaseResolution, error) {
	return f.base, f.baseErr
}

func (f *fakeResolver) LoadCommit(repo, commit string) (*store.CommitRec, error) {
	f.loadCalled = true
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	rec := f.commits[commit]
	if rec == nil {
		return nil, errors.New("missing commit")
	}
	return rec, nil
}

func testRevisionRef(commit string) client.DatasetRevisionRef {
	return client.DatasetRevisionRef{Repo: "data", Ref: commit, Kind: "commit", Commit: commit, Branch: "master"}
}

func TestResolvePairExplicitBase(t *testing.T) {
	headRec := &store.CommitRec{ID: "head"}
	baseRec := &store.CommitRec{ID: "base"}
	r := &fakeResolver{
		head:    ResolvedRevision{Ref: testRevisionRef("head"), Rec: headRec},
		base:    BaseResolution{Ref: testRevisionRef("base"), HasBase: true, Source: "explicit"},
		commits: map[string]*store.CommitRec{"base": baseRec},
	}
	pair, err := ResolvePair(r, "data", "head", "base")
	if err != nil {
		t.Fatalf("ResolvePair: %v", err)
	}
	if pair.Head.Ref.Commit != "head" || pair.Head.Rec != headRec || pair.Base == nil ||
		pair.Base.Ref.Commit != "base" || pair.Base.Rec != baseRec || pair.BaseSource != "explicit" {
		t.Fatalf("pair = %+v", pair)
	}
}

func TestResolvePairNoBasePinsNoneAndSkipsLoad(t *testing.T) {
	r := &fakeResolver{
		head: ResolvedRevision{Ref: testRevisionRef("head"), Rec: &store.CommitRec{ID: "head"}},
		base: BaseResolution{HasBase: false, Source: "parent"},
	}
	pair, err := ResolvePair(r, "data", "head", "")
	if err != nil {
		t.Fatalf("ResolvePair: %v", err)
	}
	if pair.Base != nil || pair.BaseSource != "none" || r.loadCalled {
		t.Fatalf("pair = %+v loadCalled=%t", pair, r.loadCalled)
	}
}

func TestResolvePairPropagatesErrors(t *testing.T) {
	headErr := errors.New("head failed")
	if _, err := ResolvePair(&fakeResolver{headErr: headErr}, "data", "head", ""); !errors.Is(err, headErr) {
		t.Fatalf("head error = %v", err)
	}
	baseErr := errors.New("base failed")
	r := &fakeResolver{
		head:    ResolvedRevision{Ref: testRevisionRef("head"), Rec: &store.CommitRec{ID: "head"}},
		baseErr: baseErr,
	}
	if _, err := ResolvePair(r, "data", "head", "base"); !errors.Is(err, baseErr) {
		t.Fatalf("base error = %v", err)
	}
	loadErr := errors.New("load failed")
	r = &fakeResolver{
		head:    ResolvedRevision{Ref: testRevisionRef("head"), Rec: &store.CommitRec{ID: "head"}},
		base:    BaseResolution{Ref: testRevisionRef("base"), HasBase: true, Source: "explicit"},
		loadErr: loadErr,
	}
	if _, err := ResolvePair(r, "data", "head", "base"); !errors.Is(err, loadErr) {
		t.Fatalf("load error = %v", err)
	}
}
