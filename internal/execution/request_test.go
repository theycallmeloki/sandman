package execution

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

type fakeCommits struct {
	byID     map[string]*store.CommitRec
	loaded   []string
	failWith error
}

func (f *fakeCommits) LoadCommitByID(id string) (*store.CommitRec, error) {
	f.loaded = append(f.loaded, id)
	if f.failWith != nil {
		return nil, f.failWith
	}
	cm, ok := f.byID[id]
	if !ok {
		return nil, fmt.Errorf("commit %q not found", id)
	}
	return cm, nil
}

type fakeViews struct {
	byCommit map[string]map[string]store.ViewEntry
	resolved []string
	datums   map[string][]store.DatumRef
	failWith map[string]error
}

func (f *fakeViews) ResolveViewByID(commitID string) (map[string]store.ViewEntry, error) {
	f.resolved = append(f.resolved, commitID)
	if err := f.failWith[commitID]; err != nil {
		return nil, err
	}
	v, ok := f.byCommit[commitID]
	if !ok {
		return nil, fmt.Errorf("view %q not found", commitID)
	}
	return v, nil
}

func (f *fakeViews) ViewDatums(commitID string) ([]store.DatumRef, error) {
	return f.datums[commitID], nil
}

func TestBindInputsFreezesWatchedIdentityNotBranchHead(t *testing.T) {
	in := &client.Input{Name: "ds", Repo: "ds", Branch: "production", Glob: "/*"}
	before := &client.Commit{ID: "c1", Repo: "ds", Branch: "production"}
	after := &client.Commit{ID: "c2", Repo: "ds", Branch: "production"}

	bindings := BindInputs(in, []client.Commit{*before})
	if len(bindings) != 1 {
		t.Fatalf("bindings = %+v, want 1", bindings)
	}
	if bindings[0].Commit != "c1" || bindings[0].Repo != "ds" || bindings[0].Branch != "production" {
		t.Fatalf("binding = %+v, want frozen ds/production@c1", bindings[0])
	}
	// The binding is a snapshot: mutating the head list or the commit it
	// came from cannot change the recorded request.
	before.ID = "mutated"
	after.ID = "mutated-too"
	if bindings[0].Commit != "c1" {
		t.Fatalf("binding changed with caller head mutation: %+v", bindings[0])
	}
	if err := ValidateBindings(in, bindings); err != nil {
		t.Fatalf("ValidateBindings: %v", err)
	}
}

func TestResolveBindingsCopiesAndStaysImmutable(t *testing.T) {
	in := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
	}}
	req := Request{
		Input:          in,
		BindingVersion: BindingsVersion,
		Bindings: []Binding{
			{Path: []int{0}, Key: "a", Name: "a", Repo: "a", Branch: "master", Commit: "a1"},
			{Path: []int{1}, Key: "b", Name: "b", Repo: "b", Branch: "master", Commit: ""},
		},
		InputCommits: []string{"a1"},
	}
	got, err := req.ResolveBindings(nil)
	if err != nil {
		t.Fatalf("ResolveBindings: %v", err)
	}
	if len(got) != 2 || got[0].Commit != "a1" || got[1].Commit != "" {
		t.Fatalf("resolved bindings = %+v", got)
	}
	// Mutating the returned copy cannot alter the persisted request.
	got[0].Commit = "changed"
	got[0].Path[0] = 99
	if req.Bindings[0].Commit != "a1" || req.Bindings[0].Path[0] != 0 {
		t.Fatalf("persisted request mutated through resolved copy: %+v", req.Bindings[0])
	}
}

func TestHeadsLoadsOnlyBoundCommitsAndKeepsEmptySide(t *testing.T) {
	src := &fakeCommits{byID: map[string]*store.CommitRec{
		"a1": {ID: "a1", Repo: "a", Branch: "staging", Finished: true},
		"a2": {ID: "a2", Repo: "a", Branch: "master", Finished: true},
	}}
	in := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
	}}
	// a1 was committed on staging then retargeted to production/master; the
	// binding's watched identity is authoritative. b had no head at creation.
	req := Request{
		Input:          in,
		BindingVersion: BindingsVersion,
		Bindings: []Binding{
			{Path: []int{0}, Key: "a", Name: "a", Repo: "a", Branch: "master", Commit: "a1"},
			{Path: []int{1}, Key: "b", Name: "b", Repo: "b", Branch: "master", Commit: ""},
		},
		InputCommits: []string{"a1"},
	}
	heads, err := req.Heads(src)
	if err != nil {
		t.Fatalf("Heads: %v", err)
	}
	if len(heads) != 2 {
		t.Fatalf("heads = %+v, want 2", heads)
	}
	if heads[0].ID != "a1" || heads[0].Repo != "a" || heads[0].Branch != "master" {
		t.Fatalf("heads[0] = %+v, want watched a/master@a1", heads[0])
	}
	if heads[1].ID != "" || heads[1].Repo != "b" || heads[1].Branch != "master" {
		t.Fatalf("heads[1] = %+v, want explicitly empty b/master", heads[1])
	}
	if !reflect.DeepEqual(src.loaded, []string{"a1"}) {
		t.Fatalf("loaded commits = %v, want only bound a1 (never a later branch head)", src.loaded)
	}
	if got := src.byID["a2"]; got == nil {
		t.Fatal("fixture lost a2")
	}
}

func TestMissingAndInvalidInputsFailExplicitly(t *testing.T) {
	in := &client.Input{Name: "a", Repo: "a", Branch: "master", Glob: "/*"}
	t.Run("unsupported version", func(t *testing.T) {
		_, err := (Request{Input: in, BindingVersion: BindingsVersion + 1}).ResolveBindings(&fakeCommits{})
		if err == nil || !strings.Contains(err.Error(), "unsupported input binding version") {
			t.Fatalf("err = %v, want unsupported-version error", err)
		}
	})
	t.Run("missing binding leaf", func(t *testing.T) {
		_, err := (Request{Input: in, BindingVersion: BindingsVersion}).ResolveBindings(&fakeCommits{})
		if err == nil || !strings.Contains(err.Error(), "input bindings have 0 entries, want 1") {
			t.Fatalf("err = %v, want missing-binding error", err)
		}
	})
	t.Run("duplicate binding", func(t *testing.T) {
		cross := &client.Input{Cross: []client.Input{
			{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
			{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
		}}
		_, err := (Request{Input: cross, BindingVersion: BindingsVersion, Bindings: []Binding{
			{Path: []int{0}, Key: "a", Repo: "a", Branch: "master", Commit: "c1"},
			{Path: []int{0}, Key: "a", Repo: "a", Branch: "master", Commit: "c2"},
		}}).ResolveBindings(&fakeCommits{})
		if err == nil || !strings.Contains(err.Error(), "duplicate input binding") {
			t.Fatalf("err = %v, want duplicate-binding error", err)
		}
	})
	t.Run("watched identity mismatch", func(t *testing.T) {
		_, err := (Request{Input: in, BindingVersion: BindingsVersion, Bindings: []Binding{
			{Key: "a", Repo: "a", Branch: "staging", Commit: "c1"},
		}}).ResolveBindings(&fakeCommits{})
		if err == nil || !strings.Contains(err.Error(), "watches a/staging") {
			t.Fatalf("err = %v, want watched-identity mismatch", err)
		}
	})
	t.Run("missing bound commit", func(t *testing.T) {
		req := Request{Input: in, BindingVersion: BindingsVersion, Bindings: []Binding{
			{Key: "a", Repo: "a", Branch: "master", Commit: "gone"},
		}}
		_, err := req.Heads(&fakeCommits{byID: map[string]*store.CommitRec{}})
		if err == nil || !strings.Contains(err.Error(), "input binding a: commit gone") {
			t.Fatalf("err = %v, want explicit binding-commit error", err)
		}
	})
	t.Run("legacy unmatched commit", func(t *testing.T) {
		src := &fakeCommits{byID: map[string]*store.CommitRec{
			"stg": {ID: "stg", Repo: "a", Branch: "staging", Finished: true},
		}}
		_, err := (Request{Input: in, InputCommits: []string{"stg"}}).Heads(src)
		if err == nil || !strings.Contains(err.Error(), "matches no input side") {
			t.Fatalf("err = %v, want unmatched legacy commit error", err)
		}
	})
}

func TestLegacyBindingsCompatibility(t *testing.T) {
	in := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
	}}
	src := &fakeCommits{byID: map[string]*store.CommitRec{
		"a1": {ID: "a1", Repo: "a", Branch: "master", Finished: true},
		"b1": {ID: "b1", Repo: "b", Branch: "master", Finished: true},
	}}
	// Legacy record: no version, no explicit bindings; commits are matched
	// by original repo/branch in deterministic leaf order.
	heads, err := Request{Input: in, InputCommits: []string{"b1", "a1"}}.Heads(src)
	if err != nil {
		t.Fatalf("legacy Heads: %v", err)
	}
	if len(heads) != 2 || heads[0].ID != "a1" || heads[1].ID != "b1" {
		t.Fatalf("legacy heads = %+v, want a1/b1", heads)
	}
}

func TestMaterializeResolvesFrozenViewsWithoutHeadExpansion(t *testing.T) {
	views := &fakeViews{
		byCommit: map[string]map[string]store.ViewEntry{
			"a1": {"a.txt": {}},
			"b1": {"b.txt": {}},
		},
		datums: map[string][]store.DatumRef{
			"a1": {{Path: "a.txt", Hash: "ha"}},
			"b1": {{Path: "b.txt", Hash: "hb"}},
		},
	}
	src := &fakeCommits{byID: map[string]*store.CommitRec{
		"a1": {ID: "a1", Repo: "a", Branch: "master", Finished: true},
		"b1": {ID: "b1", Repo: "b", Branch: "master", Finished: true},
	}}
	shape := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
	}}
	req := Request{
		Input:          shape,
		BindingVersion: BindingsVersion,
		Bindings: []Binding{
			{Path: []int{0}, Key: "a", Name: "a", Repo: "a", Branch: "master", Commit: "a1"},
			{Path: []int{1}, Key: "b", Name: "b", Repo: "b", Branch: "master", Commit: "b1"},
		},
		InputCommits: []string{"a1", "b1"},
	}
	mat, err := Materialize(shape, req, src, views)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if len(mat.Bindings) != 2 || len(mat.Sides) != 2 || mat.Sides[0].Name != "a" || mat.Sides[1].Name != "b" {
		t.Fatalf("materialized sides/bindings = %+v / %+v", mat.Sides, mat.Bindings)
	}
	if _, ok := mat.Views["a"]["a.txt"]; !ok {
		t.Fatalf("view a missing a.txt: %+v", mat.Views)
	}
	if _, ok := mat.Views["b"]["b.txt"]; !ok {
		t.Fatalf("view b missing b.txt: %+v", mat.Views)
	}
	if len(mat.TopHeads) != 2 || mat.TopHeads[0].ID != "a1" || mat.TopHeads[1].ID != "b1" {
		t.Fatalf("top heads = %+v, want frozen a1/b1", mat.TopHeads)
	}
	if !reflect.DeepEqual(views.resolved, []string{"a1", "b1"}) {
		t.Fatalf("resolved views = %v, want only frozen commits", views.resolved)
	}
	if len(mat.LogDatums) != 2 || mat.LogDatums[0].Path != "a.txt" || mat.LogDatums[1].Path != "b.txt" {
		t.Fatalf("log datums = %+v", mat.LogDatums)
	}

	// Moving branch heads after the fact cannot alter materialization: only
	// the bound commits exist in the sources consulted.
	delete(src.byID, "a1")
	delete(views.byCommit, "a1")
	// A fresh materialization of the same frozen request fails explicitly
	// on the missing view, never substituting a newer head.
	if _, err := Materialize(shape, req, src, views); err == nil || !strings.Contains(err.Error(), "materialize input:") {
		t.Fatalf("missing view err = %v, want materialize input error", err)
	}
}

func TestMaterializeEmptyBindingDoesNotResolveView(t *testing.T) {
	views := &fakeViews{byCommit: map[string]map[string]store.ViewEntry{}}
	src := &fakeCommits{byID: map[string]*store.CommitRec{}}
	shape := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
	}}
	req := Request{
		Input:          shape,
		BindingVersion: BindingsVersion,
		Bindings: []Binding{
			{Path: []int{0}, Key: "a", Name: "a", Repo: "a", Branch: "master", Commit: ""},
			{Path: []int{1}, Key: "b", Name: "b", Repo: "b", Branch: "master", Commit: ""},
		},
	}
	mat, err := Materialize(shape, req, src, views)
	if err != nil {
		t.Fatalf("Materialize empty bindings: %v", err)
	}
	if len(views.resolved) != 0 {
		t.Fatalf("resolved views = %v, want none for explicitly empty sides", views.resolved)
	}
	if len(mat.TopHeads) != 2 || mat.TopHeads[0].ID != "" || mat.TopHeads[1].ID != "" {
		t.Fatalf("top heads = %+v, want empty", mat.TopHeads)
	}
	if len(mat.Views) != 0 || len(mat.LogDatums) != 0 {
		t.Fatalf("materialized empty request has views/datums: %+v %+v", mat.Views, mat.LogDatums)
	}
}

func TestMaterializeWrapsBindingErrorsAsExecutionRequest(t *testing.T) {
	shape := &client.Input{Name: "a", Repo: "a", Branch: "master", Glob: "/*"}
	req := Request{Input: shape, BindingVersion: BindingsVersion}
	_, err := Materialize(shape, req, &fakeCommits{}, &fakeViews{})
	if err == nil || !strings.Contains(err.Error(), "execution request:") {
		t.Fatalf("err = %v, want execution request prefix", err)
	}
}
