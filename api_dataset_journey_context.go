package main

// Request-scoped resolved investigation context. The journey resolves the
// requested subject and comparison base exactly once, pins their immutable
// commit records, and gives every subordinate stage those resolved revisions.
// Mutable branch-head observations are recorded separately and never replace
// the resolved snapshot facts. See docs/reference/dataset-page-api.md.

import (
	"fmt"

	"sandman/client"
	"sandman/internal/revision"
)

// journeyRequestedRef is the caller-facing display metadata exactly as
// requested. It is kept separate from resolved commit snapshots.
type journeyRequestedRef struct {
	Repo        string
	Ref         string
	Base        string
	Destination string
	Job         string
	Pipeline    string
}

// journeyDestinationResolution is the single destination identity/plan
// resolution shared by the comparison and promotion/recovery stages. Raw is
// the requested or inferred destination ref; Repo/Branch identify the
// destination branch even when its plan is unavailable; Plan is non-nil only
// when the destination plan resolved; Err carries the explicit unavailable
// reason; PinnedCommit is the caller-supplied captured destination head used
// to report movement without rewriting the historical snapshot.
type journeyDestinationResolution struct {
	Raw          string
	Repo         string
	Branch       string
	Plan         *client.RevisionComparisonDestinationPlan
	Err          error
	PinnedCommit string
}

type journeyLimits struct {
	JobsLimit        int
	EvaluationsLimit int
	MaxFiles         int
	MaxRows          int
	MaxBytes         int
}

// journeyResolvedContext is one immutable snapshot for the whole request.
// Subject and Base carry resolved refs together with their commit records;
// neither is ever re-resolved after validate succeeds.
type journeyResolvedContext struct {
	Requested  journeyRequestedRef
	Subject    revision.ResolvedRevision
	Base       *revision.ResolvedRevision
	BaseSource string
	Limits     journeyLimits
}

// validate asserts the context invariants: immutable commit ids match their
// records, base presence and source agree, and requested metadata is intact.
func (c journeyResolvedContext) validate() error {
	if c.Requested.Repo == "" || c.Requested.Ref == "" {
		return fmt.Errorf("requested repo and ref are required")
	}
	if c.Subject.Ref.Repo == "" || c.Subject.Ref.Commit == "" || c.Subject.Rec == nil {
		return fmt.Errorf("resolved subject is incomplete")
	}
	if c.Subject.Rec.ID != c.Subject.Ref.Commit {
		return fmt.Errorf("subject commit %q does not match resolved record %q", c.Subject.Ref.Commit, c.Subject.Rec.ID)
	}
	if c.Subject.Rec.Repo != "" && c.Subject.Rec.Repo != c.Subject.Ref.Repo {
		return fmt.Errorf("subject record repo %q does not match resolved repo %q", c.Subject.Rec.Repo, c.Subject.Ref.Repo)
	}
	if c.Base == nil {
		if c.BaseSource != "none" {
			return fmt.Errorf("base source %q requires a resolved base", c.BaseSource)
		}
		return nil
	}
	if c.Base.Ref.Repo == "" || c.Base.Ref.Commit == "" || c.Base.Rec == nil {
		return fmt.Errorf("resolved base is incomplete")
	}
	if c.Base.Rec.ID != c.Base.Ref.Commit {
		return fmt.Errorf("base commit %q does not match resolved record %q", c.Base.Ref.Commit, c.Base.Rec.ID)
	}
	if c.Base.Ref.Repo != c.Subject.Ref.Repo {
		return fmt.Errorf("base repo %q does not match subject repo %q", c.Base.Ref.Repo, c.Subject.Ref.Repo)
	}
	if c.BaseSource == "" || c.BaseSource == "none" {
		return fmt.Errorf("resolved base requires an explicit or parent source")
	}
	return nil
}

// comparisonPair projects the fixed context into the shared revision
// comparison pair without resolving anything again.
func (c journeyResolvedContext) comparisonPair() revision.ResolvedPair {
	pair := revision.ResolvedPair{
		Head:       revision.ResolvedRevision{Ref: c.Subject.Ref, Rec: c.Subject.Rec},
		BaseSource: c.BaseSource,
	}
	if c.Base != nil {
		base := revision.ResolvedRevision{Ref: c.Base.Ref, Rec: c.Base.Rec}
		pair.Base = &base
	}
	return pair
}

// resolveJourneyContext resolves subject and base once at journey entry and
// validates the immutable snapshot invariants.
func (d *daemon) resolveJourneyContext(p journeyParams) (journeyResolvedContext, error) {
	subject, err := d.datasets().ResolveRevision(p.repo, p.ref)
	if err != nil {
		return journeyResolvedContext{}, err
	}
	baseRef, hasBase, baseSource, _, berr := d.datasetResolveBase(subject, p.base)
	if berr != nil {
		return journeyResolvedContext{}, berr
	}
	ctx := journeyResolvedContext{
		Requested: journeyRequestedRef{
			Repo:        p.repo,
			Ref:         p.ref,
			Base:        p.base,
			Destination: p.destination,
			Job:         p.job,
			Pipeline:    p.pipeline,
		},
		Subject:    subject,
		BaseSource: "none",
		Limits: journeyLimits{
			JobsLimit:        p.jobsLimit,
			EvaluationsLimit: p.evaluationsLimit,
			MaxFiles:         p.maxFiles,
			MaxRows:          p.maxRows,
			MaxBytes:         p.maxBytes,
		},
	}
	if hasBase {
		rec, lerr := d.store.LoadCommit(subject.Ref.Repo, baseRef.Commit)
		if lerr != nil {
			return journeyResolvedContext{}, internal("base commit %q could not be read: %v", baseRef.Commit, lerr)
		}
		ctx.Base = &revision.ResolvedRevision{Ref: baseRef, Rec: rec}
		ctx.BaseSource = baseSource
	}
	if verr := ctx.validate(); verr != nil {
		return journeyResolvedContext{}, internal("investigation snapshot invariants: %v", verr)
	}
	return ctx, nil
}

// journeyHeadTracker records mutable branch-head observations without
// touching the immutable snapshot commit.
type journeyHeadTracker struct {
	repo           string
	branch         string
	snapshotCommit string
	observed       []string
	seen           bool
}

func newJourneyHeadTracker(repo, branch, snapshotCommit string) *journeyHeadTracker {
	return &journeyHeadTracker{repo: repo, branch: branch, snapshotCommit: snapshotCommit}
}

func (t *journeyHeadTracker) observe(commit string) {
	if t == nil {
		return
	}
	t.seen = true
	t.observed = append(t.observed, commit)
}

func (t *journeyHeadTracker) snapshot() client.DatasetJourneyHeadObservation {
	if t == nil {
		return client.DatasetJourneyHeadObservation{}
	}
	out := client.DatasetJourneyHeadObservation{
		Repo:           t.repo,
		Branch:         t.branch,
		SnapshotCommit: t.snapshotCommit,
	}
	if !t.seen || len(t.observed) == 0 {
		return out
	}
	end := t.observed[len(t.observed)-1]
	out.Commit = end
	out.Available = end != ""
	out.Moved = out.Available && end != t.snapshotCommit
	changed := false
	prev := t.snapshotCommit
	for _, c := range t.observed {
		if c != prev {
			changed = true
		}
		prev = c
	}
	out.ChangedDuringRequest = changed
	return out
}

// observeJourneyHead reads one current branch head observation.
func (d *daemon) observeJourneyHead(repo, branch string) string {
	return d.store.HeadCommit(repo, branch)
}

// setJourneyStageHook installs a deterministic test seam at journey
// resolution boundaries; production leaves it nil.
func (d *daemon) setJourneyStageHook(fn func(stage string)) {
	rt := d.runtime()
	rt.journeyHookMu.Lock()
	rt.journeyStageHook = fn
	rt.journeyHookMu.Unlock()
}

func (d *daemon) callJourneyStageHook(stage string) {
	rt := d.runtime()
	rt.journeyHookMu.Lock()
	fn := rt.journeyStageHook
	rt.journeyHookMu.Unlock()
	if fn != nil {
		fn(stage)
	}
}

// setJourneyDestinationPlanHook installs a deterministic test seam invoked
// once per destination plan resolution; production leaves it nil.
func (d *daemon) setJourneyDestinationPlanHook(fn func()) {
	rt := d.runtime()
	rt.journeyHookMu.Lock()
	rt.journeyDestinationPlanHook = fn
	rt.journeyHookMu.Unlock()
}

func (d *daemon) callJourneyDestinationPlanHook() {
	rt := d.runtime()
	rt.journeyHookMu.Lock()
	fn := rt.journeyDestinationPlanHook
	rt.journeyHookMu.Unlock()
	if fn != nil {
		fn()
	}
}

// journeyBaseRelationshipFor derives the explicit relationship between the
// resolved subject and base: a base commit equal to the subject's immediate
// parent is a verified Parent revision (even when explicitly requested);
// any other base is a Comparison base. It never infers chronology from
// argument order.
func journeyBaseRelationshipFor(ctx journeyResolvedContext) *client.DatasetJourneyBaseRelationship {
	rel := &client.DatasetJourneyBaseRelationship{
		Kind:   client.DatasetJourneyBaseRelationshipNone,
		Label:  client.DatasetJourneyBaseRelationshipLabelComparisonBase,
		Source: "none",
	}
	if ctx.Base == nil || ctx.Base.Ref.Commit == "" {
		return rel
	}
	rel.Repo = ctx.Base.Ref.Repo
	rel.Ref = ctx.Base.Ref.Ref
	rel.Commit = ctx.Base.Ref.Commit
	rel.Source = ctx.BaseSource
	if rel.Source == "" || rel.Source == "none" {
		rel.Source = "explicit"
	}
	if ctx.Subject.Rec != nil && ctx.Subject.Rec.ParentID != "" && ctx.Subject.Rec.ParentID == ctx.Base.Ref.Commit {
		rel.Kind = client.DatasetJourneyBaseRelationshipParent
		rel.Label = client.DatasetJourneyBaseRelationshipLabelParent
		return rel
	}
	rel.Kind = client.DatasetJourneyBaseRelationshipComparisonBase
	rel.Label = client.DatasetJourneyBaseRelationshipLabelComparisonBase
	return rel
}
