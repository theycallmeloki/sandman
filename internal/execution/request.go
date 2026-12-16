// Package execution owns immutable execution-request materialization:
// explicit per-input-leaf bindings, their validation, and their resolution
// into the frozen views and per-side heads a job consumes.
//
// A job's bindings are the sole authority for what it reads. Dispatch never
// re-resolves a branch head: a binding with a commit ID materializes that
// exact commit (with its watched repo/branch identity), a binding with an
// empty commit stays explicitly empty, and a missing or unresolvable
// binding fails the request. The package holds no daemon state or globals;
// the store's commit/view queries arrive through narrow interfaces.
package execution

import (
	"fmt"

	"sandman/client"
	"sandman/internal/store"
)

// BindingsVersion is the current durable input-binding schema version.
// Legacy job records carry no bindings and version 0.
const BindingsVersion = 1

// Binding is one immutable per-input-side commitment recorded on a job.
// Path is the index path from the root input through nested
// cross/join/group/union containers to the leaf side; Key is the view key
// the leaf's resolved view is stored under (including union branch
// naming); Name is the leaf's declared input name; Repo and Branch are the
// watched repository/branch identity; Commit is the immutable commit ID
// (empty when the side was explicitly empty at job creation).
type Binding struct {
	Path   []int  `json:"path,omitempty"`
	Key    string `json:"key"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// Leaf is one repo-scoped leaf of an input declaration together with the
// view key and nested path it occupies.
type Leaf struct {
	Path  []int
	Key   string
	Name  string
	Input client.Input
}

// sideKey is the resolve-loop key for a repo side: its declared name, else
// its repo.
func sideKey(s client.Input) string {
	if s.Name != "" {
		return s.Name
	}
	return s.Repo
}

// unionBranchKey names the view key of one union branch: the branch's name
// (or repo) plus its branch, so two branches of one repo stay distinct.
func unionBranchKey(b client.Input) string {
	n := b.Name
	if n == "" {
		n = b.Repo
	}
	return n + "@" + client.InputBranch(b)
}

// InputLeaves walks an input declaration and returns its repo-scoped
// leaves in declaration order, matching the recursive resolution order the
// execution path uses for cross/join/group/union nesting.
func InputLeaves(in *client.Input) []Leaf {
	var out []Leaf
	var walk func(node *client.Input, path []int, incomingKey string)
	walk = func(node *client.Input, path []int, incomingKey string) {
		if node == nil {
			return
		}
		childPath := func(i int) []int {
			p := make([]int, len(path)+1)
			copy(p, path)
			p[len(path)] = i
			return p
		}
		switch {
		case len(node.Cross) > 0:
			for i := range node.Cross {
				walk(&node.Cross[i], childPath(i), "")
			}
			return
		case len(node.Join) > 0:
			for i := range node.Join {
				walk(&node.Join[i], childPath(i), "")
			}
			return
		case len(node.Group) > 0:
			for i := range node.Group {
				walk(&node.Group[i], childPath(i), "")
			}
			return
		case len(node.Union) > 0:
			for i := range node.Union {
				walk(&node.Union[i], childPath(i), unionBranchKey(node.Union[i]))
			}
			return
		}
		key := incomingKey
		if key == "" {
			key = sideKey(*node)
		}
		p := make([]int, len(path))
		copy(p, path)
		out = append(out, Leaf{Path: p, Key: key, Name: node.Name, Input: *node})
	}
	walk(in, nil, "")
	return out
}

// BindingLabel names a binding in diagnostics.
func BindingLabel(b Binding) string {
	if b.Key != "" {
		return b.Key
	}
	if b.Repo != "" {
		return b.Repo + "@" + b.Branch
	}
	return "input"
}

// cloneBinding returns a copy safe to hand to a caller: mutating the copy
// (including its Path slice) cannot change the persisted request.
func cloneBinding(b Binding) Binding {
	cp := b
	if b.Path != nil {
		cp.Path = append([]int(nil), b.Path...)
	}
	return cp
}

// cloneBindings copies every binding deeply.
func cloneBindings(in []Binding) []Binding {
	if in == nil {
		return nil
	}
	out := make([]Binding, len(in))
	for i, b := range in {
		out[i] = cloneBinding(b)
	}
	return out
}

// ValidateBindings checks that a versioned binding set covers every input
// leaf exactly once and preserves each leaf's watched repo/branch. A
// missing binding is an explicit unsatisfied execution request, never a
// cue to read the current branch head.
func ValidateBindings(in *client.Input, bindings []Binding) error {
	leaves := InputLeaves(in)
	if len(bindings) != len(leaves) {
		return fmt.Errorf("input bindings have %d entries, want %d input sides", len(bindings), len(leaves))
	}
	byPath := make(map[string]Binding, len(bindings))
	for _, b := range bindings {
		k := fmt.Sprint(b.Path)
		if _, dup := byPath[k]; dup {
			return fmt.Errorf("duplicate input binding for %s", BindingLabel(b))
		}
		byPath[k] = b
	}
	for _, l := range leaves {
		b, ok := byPath[fmt.Sprint(l.Path)]
		if !ok {
			return fmt.Errorf("missing input binding for input side %s", l.Key)
		}
		if b.Key == "" {
			return fmt.Errorf("input binding for side %s has no input key", l.Key)
		}
		if b.Repo != l.Input.Repo || b.Branch != client.InputBranch(l.Input) {
			return fmt.Errorf("input binding %s watches %s/%s, input declares %s/%s",
				BindingLabel(b), b.Repo, b.Branch, l.Input.Repo, client.InputBranch(l.Input))
		}
	}
	return nil
}

// BindInputs builds explicit bindings for every input leaf from a pairing
// of commits. A head matches a leaf by its watched repo/branch identity
// (repairing the historical mistake of matching a commit's original
// branch); when no head matches, the leaf is bound explicitly empty.
func BindInputs(in *client.Input, heads []client.Commit) []Binding {
	leaves := InputLeaves(in)
	bindings := make([]Binding, len(leaves))
	for i, l := range leaves {
		branch := client.InputBranch(l.Input)
		b := Binding{
			Path:   append([]int{}, l.Path...),
			Key:    l.Key,
			Name:   l.Name,
			Repo:   l.Input.Repo,
			Branch: branch,
		}
		match := -1
		for j, h := range heads {
			if h.ID != "" && h.Repo == l.Input.Repo && h.Branch == branch {
				match = j
				break
			}
		}
		if match < 0 && len(heads) == len(leaves) {
			h := heads[i]
			if h.ID != "" &&
				(h.Repo == "" || h.Repo == l.Input.Repo) &&
				(h.Branch == "" || h.Branch == branch) {
				match = i
			}
		}
		if match >= 0 {
			b.Commit = heads[match].ID
		}
		bindings[i] = b
	}
	return bindings
}

// CommitSource loads a commit by its immutable ID. *store.Store satisfies
// it; tests can supply a narrow fake.
type CommitSource interface {
	LoadCommitByID(commitID string) (*store.CommitRec, error)
}

// ViewSource resolves a commit's view and log datum refs. *store.Store
// satisfies it.
type ViewSource interface {
	ResolveViewByID(commitID string) (map[string]store.ViewEntry, error)
	ViewDatums(commitID string) ([]store.DatumRef, error)
}

// Request is the persisted, immutable execution request of one job: the
// pipeline input snapshot it was created under, its binding schema version,
// explicit per-leaf bindings, and the frozen commit set (legacy records
// only rely on the commit set).
type Request struct {
	Input          *client.Input
	BindingVersion int
	Bindings       []Binding
	InputCommits   []string
}

// ResolveBindings returns the request's frozen per-leaf bindings.
// Versioned records validate their explicit bindings; legacy records use
// the documented compatibility path matching frozen InputCommits by each
// commit's original repo/branch.
func (r Request) ResolveBindings(commits CommitSource) ([]Binding, error) {
	if r.Input == nil {
		return nil, nil
	}
	if r.BindingVersion > BindingsVersion {
		return nil, fmt.Errorf("unsupported input binding version %d (max %d)",
			r.BindingVersion, BindingsVersion)
	}
	if r.BindingVersion > 0 || len(r.Bindings) > 0 {
		if err := ValidateBindings(r.Input, r.Bindings); err != nil {
			return nil, err
		}
		return cloneBindings(r.Bindings), nil
	}
	return LegacyBindings(r.Input, r.InputCommits, commits)
}

// LegacyBindings is the documented compatibility path for legacy job
// records created before input bindings existed: each frozen InputCommits
// entry is loaded and matched to input leaves by the commit record's
// original repo/branch. A commit that matches no side is an explicit
// reconstruction error (never a silently empty side), and an unmatched
// leaf stays explicitly empty — current branch heads are never consulted.
func LegacyBindings(in *client.Input, commits []string, source CommitSource) ([]Binding, error) {
	leaves := InputLeaves(in)
	bindings := make([]Binding, len(leaves))
	for i, l := range leaves {
		bindings[i] = Binding{
			Path:   append([]int{}, l.Path...),
			Key:    l.Key,
			Name:   l.Name,
			Repo:   l.Input.Repo,
			Branch: client.InputBranch(l.Input),
		}
	}
	for _, id := range commits {
		if source == nil {
			return nil, fmt.Errorf("input commit %s: no commit source", id)
		}
		cm, err := source.LoadCommitByID(id)
		if err != nil {
			return nil, fmt.Errorf("input commit %s: %w", id, err)
		}
		matched := false
		for i, l := range leaves {
			if l.Input.Repo == "" || l.Input.Repo != cm.Repo || client.InputBranch(l.Input) != cm.Branch {
				continue
			}
			matched = true
			if bindings[i].Commit == "" {
				bindings[i].Commit = cm.ID
			}
		}
		if !matched {
			return nil, fmt.Errorf("legacy input commit %s (repo %s branch %s) matches no input side",
				id, cm.Repo, cm.Branch)
		}
	}
	return bindings, nil
}

// Heads materializes the request's bindings into per-binding commit
// identities. Versioned records reconstruct from their explicit bindings —
// every binding's immutable commit is loaded by ID and returned with its
// watched repo/branch, never matched by the commit's original branch or
// re-read from a branch head. Legacy records use LegacyBindings. A binding
// that cannot be loaded fails the request instead of falling back to the
// current head; a binding with an empty commit stays explicitly
// unsatisfied (empty) and is never filled from a later head.
func (r Request) Heads(commits CommitSource) ([]client.Commit, error) {
	if r.Input == nil {
		return nil, nil
	}
	bindings, err := r.ResolveBindings(commits)
	if err != nil {
		return nil, err
	}
	heads := make([]client.Commit, len(bindings))
	for i, b := range bindings {
		if b.Commit == "" {
			// Explicitly unsatisfied/empty side at job creation: keep its
			// watched identity, never its current branch head.
			heads[i] = client.Commit{Repo: b.Repo, Branch: b.Branch}
			continue
		}
		if commits == nil {
			return nil, fmt.Errorf("input binding %s: commit %s: no commit source", BindingLabel(b), b.Commit)
		}
		cm, err := commits.LoadCommitByID(b.Commit)
		if err != nil {
			return nil, fmt.Errorf("input binding %s: commit %s: %w", BindingLabel(b), b.Commit, err)
		}
		if b.Repo != "" && cm.Repo != b.Repo {
			return nil, fmt.Errorf("input binding %s: commit %s belongs to repo %q, want %q",
				BindingLabel(b), b.Commit, cm.Repo, b.Repo)
		}
		repo := b.Repo
		if repo == "" {
			repo = cm.Repo
		}
		heads[i] = client.Commit{ID: cm.ID, Repo: repo, Branch: b.Branch}
	}
	return heads, nil
}

// Materialized is a request resolved into the exact immutable inputs a job
// executes against: the validated bindings, the normalized per-side input
// declarations, the views keyed by binding view key (and by top-level side
// name), the frozen per-side heads, and the log datum refs.
type Materialized struct {
	Bindings  []Binding
	Sides     []client.Input
	Views     map[string]map[string]store.ViewEntry
	TopHeads  []client.Commit
	LogDatums []store.DatumRef
}

// Materialize resolves a job's persisted execution request against the
// pipeline input shape into frozen views and per-side heads. Bindings are
// authoritative: every non-empty binding commit is resolved by ID (cached
// across leaves sharing a commit), an empty binding contributes no view,
// and no current branch head is ever read. Errors carry the execution-stage
// prefix used by the job record: binding validation failures are
// "execution request: ..." and view materialization failures are
// "materialize input: ...".
func Materialize(shape *client.Input, req Request, commits CommitSource, views ViewSource) (*Materialized, error) {
	out := &Materialized{
		Views: map[string]map[string]store.ViewEntry{},
	}
	sides := client.InputSides(shape)
	for i := range sides {
		if sides[i].Name == "" {
			sides[i].Name = sides[i].Repo
		}
	}
	out.Sides = sides

	bindings, err := req.ResolveBindings(commits)
	if err != nil {
		return nil, fmt.Errorf("execution request: %w", err)
	}
	out.Bindings = bindings

	viewCache := map[string]map[string]store.ViewEntry{}
	resolveView := func(commitID string) (map[string]store.ViewEntry, error) {
		if v, ok := viewCache[commitID]; ok {
			return v, nil
		}
		if views == nil {
			return nil, fmt.Errorf("no view source")
		}
		v, err := views.ResolveViewByID(commitID)
		if err != nil {
			return nil, err
		}
		viewCache[commitID] = v
		return v, nil
	}
	for _, b := range bindings {
		if b.Commit == "" {
			continue // explicitly unsatisfied/empty side at job creation
		}
		view, err := resolveView(b.Commit)
		if err != nil {
			return nil, fmt.Errorf("materialize input: %w", err)
		}
		out.Views[b.Key] = view
	}

	// Derive the top-level per-side heads from the same frozen bindings
	// (not from the caller's heads argument), so job env and log datum
	// attribution also reflect the immutable request.
	bindingByPath := make(map[string]Binding, len(bindings))
	for _, b := range bindings {
		bindingByPath[fmt.Sprint(b.Path)] = b
	}
	topHeads := make([]client.Commit, len(sides))
	for i := range sides {
		var p []int
		if shape != nil && (len(shape.Cross) > 0 || len(shape.Join) > 0 || len(shape.Group) > 0 || len(shape.Union) > 0) {
			p = []int{i}
		}
		if b, ok := bindingByPath[fmt.Sprint(p)]; ok && b.Commit != "" {
			topHeads[i] = client.Commit{ID: b.Commit, Repo: b.Repo, Branch: b.Branch}
		}
	}
	out.TopHeads = topHeads

	for i, s := range sides {
		if len(s.Union) > 0 {
			// a union member of a cross contributes its own merged datums
			// even though it has no single head commit
			continue
		}
		head := topHeads[i]
		if head.ID == "" {
			continue
		}
		view, ok := viewCache[head.ID]
		if !ok {
			return nil, fmt.Errorf("materialize input: binding commit %s was not resolved", head.ID)
		}
		out.Views[s.Name] = view
	}

	for _, head := range topHeads {
		if head.ID == "" || views == nil {
			continue
		}
		if vd, err := views.ViewDatums(head.ID); err == nil {
			out.LogDatums = append(out.LogDatums, vd...)
		}
	}
	return out, nil
}
