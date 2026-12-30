package main

import (
	"testing"

	"sandman/client"
	"sandman/internal/revision"
	"sandman/internal/store"
)

func TestJourneyResolvedContextInvariants(t *testing.T) {
	subjectRec := &store.CommitRec{ID: "2222222222222222", Repo: "data", Branch: "master"}
	baseRec := &store.CommitRec{ID: "1111111111111111", Repo: "data", Branch: "master"}
	ctx := journeyResolvedContext{
		Requested: journeyRequestedRef{Repo: "data", Ref: "master", Base: "basebranch", Destination: "data@prod"},
		Subject: revision.ResolvedRevision{
			Ref: client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: subjectRec.ID, Branch: "master"},
			Rec: subjectRec,
		},
		Base: &revision.ResolvedRevision{
			Ref: client.DatasetRevisionRef{Repo: "data", Ref: "basebranch", Kind: "branch", Commit: baseRec.ID, Branch: "basebranch"},
			Rec: baseRec,
		},
		BaseSource: "explicit",
		Limits:     journeyLimits{JobsLimit: 100, EvaluationsLimit: 20, MaxFiles: 50, MaxRows: 500, MaxBytes: 1048576},
	}
	if err := ctx.validate(); err != nil {
		t.Fatalf("valid context rejected: %v", err)
	}
	// Requested display metadata stays exactly as requested while the
	// resolved snapshot holds the immutable commit ids.
	if ctx.Requested.Ref != "master" || ctx.Requested.Base != "basebranch" ||
		ctx.Subject.Ref.Commit != subjectRec.ID || ctx.Base.Ref.Commit != baseRec.ID {
		t.Fatalf("requested/resolved metadata mixed: %+v", ctx)
	}
	pair := ctx.comparisonPair()
	if pair.Head.Ref.Commit != subjectRec.ID || pair.Base == nil || pair.Base.Ref.Commit != baseRec.ID || pair.BaseSource != "explicit" {
		t.Fatalf("comparison pair = %+v", pair)
	}

	badSubject := ctx
	badSubject.Subject.Rec = &store.CommitRec{ID: "3333333333333333", Repo: "data"}
	if err := badSubject.validate(); err == nil {
		t.Fatal("subject commit/record mismatch must fail validation")
	}
	badBaseSource := ctx
	badBaseSource.BaseSource = "none"
	if err := badBaseSource.validate(); err == nil {
		t.Fatal("resolved base with source none must fail validation")
	}
	noBase := ctx
	noBase.Base = nil
	if err := noBase.validate(); err == nil {
		t.Fatal("missing base with non-none source must fail validation")
	}
	noBase.BaseSource = "none"
	if err := noBase.validate(); err != nil {
		t.Fatalf("no-base context rejected: %v", err)
	}
	if p := noBase.comparisonPair(); p.Base != nil || p.BaseSource != "none" {
		t.Fatalf("no-base comparison pair = %+v", p)
	}

	// The context's resolved subject stays immutable even when a branch head
	// observation shows movement.
	tracker := newJourneyHeadTracker("data", "master", subjectRec.ID)
	tracker.observe("3333333333333333")
	tracker.observe("4444444444444444")
	head := tracker.snapshot()
	if head.SnapshotCommit != subjectRec.ID || head.Commit != "4444444444444444" ||
		!head.Available || !head.Moved || !head.ChangedDuringRequest {
		t.Fatalf("head observation = %+v", head)
	}
	unchanged := newJourneyHeadTracker("data", "master", subjectRec.ID)
	unchanged.observe(subjectRec.ID)
	unchanged.observe(subjectRec.ID)
	if got := unchanged.snapshot(); got.Moved || got.ChangedDuringRequest || !got.Available {
		t.Fatalf("unchanged head observation = %+v", got)
	}
	deleted := newJourneyHeadTracker("data", "master", subjectRec.ID)
	deleted.observe("")
	if got := deleted.snapshot(); got.Available || got.Moved || !got.ChangedDuringRequest || got.Commit != "" {
		t.Fatalf("deleted branch observation = %+v", got)
	}
}
