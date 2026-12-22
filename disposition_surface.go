package main

// Read-only producer-disposition summaries for job/commit inspection, explain,
// and revision-assessment surfaces. The daemon scans the immutable disposition
// root independently of job directories so deleted producer jobs remain
// inspectable, and never mutates, normalizes, or rewrites disposition files.

import (
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/store"
)

const (
	dispositionSurfaceMaxIssues = 16

	dispositionSurfaceMissingCode          = "producer_disposition_missing"
	dispositionSurfaceUnreadableCode       = "producer_disposition_unreadable"
	dispositionSurfaceConflictCode         = "producer_disposition_conflict"
	dispositionSurfaceManualCode           = "manual_commit"
	dispositionSurfaceRecordDeletedCode    = "producer_record_deleted"
	dispositionSurfaceProducerStateMissing = "producer_state_missing"
)

func dispositionSummaryEmpty(origin, ownership string, required bool, repo, outputCommit string) *client.DispositionSummary {
	return &client.DispositionSummary{
		Origin:          origin,
		Ownership:       ownership,
		Required:        required,
		Repo:            repo,
		OutputCommit:    outputCommit,
		Reason:          client.DispositionReason{},
		BlockingReasons: []string{},
		Digests:         client.DispositionDigestSummary{},
	}
}

func dispositionDigestPresence(dg disposition.Digests) client.DispositionDigestSummary {
	out := client.DispositionDigestSummary{
		Scheme:           dg.Scheme,
		Commit:           dg.Commit != nil,
		Job:              dg.Job != nil,
		Manifest:         dg.Manifest != nil,
		QualityReport:    dg.QualityReport != nil,
		ProtectedMirror:  dg.ProtectedMirror != nil,
		Assessment:       dg.AssessmentID != "" || dg.AssessmentHash != "",
		PipelineVersion:  dg.PipelineVersion != nil,
		ArtifactManifest: dg.ArtifactManifest != nil,
		Bindings:         dg.Bindings != nil,
	}
	out.Present = out.Scheme != "" || out.Commit || out.Job || out.Manifest ||
		out.QualityReport || out.ProtectedMirror || out.Assessment ||
		out.PipelineVersion || out.ArtifactManifest || out.Bindings
	return out
}

func dispositionBlockingCopy(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func dispositionSummaryFromRecord(rec *disposition.Record) *client.DispositionSummary {
	if rec == nil {
		return nil
	}
	required := rec.Ownership != disposition.OwnershipManual
	out := dispositionSummaryEmpty(client.DispositionOriginPersisted, rec.Ownership, required, rec.Repo, rec.OutputCommit)
	out.Available = true
	out.Persisted = true
	out.ID = rec.ID
	out.DispositionHash = rec.RecordHash
	out.Completeness = rec.Completeness
	out.State = rec.Execution.State
	out.Outcome = rec.Execution.Outcome
	out.Source = rec.Source
	out.ProducerKind = rec.Producer.Kind
	out.ProducerJobID = rec.Producer.JobID
	out.Pipeline = rec.Producer.Pipeline
	out.PipelineVersion = rec.Producer.PipelineVersion
	out.ManualRun = rec.Producer.ManualRun || rec.Producer.Kind == disposition.ProducerManualRun
	out.Reason = client.DispositionReason{Code: rec.Reason.Code, Message: rec.Reason.Message}
	out.BlockingReasons = dispositionBlockingCopy(rec.BlockingReasons)
	out.PublicationOutcome = rec.Publication.Outcome
	out.OutputCommitLifecycle = rec.Publication.OutputCommitLifecycle
	out.QualityEvidenceState = rec.Quality.EvidenceState
	out.Digests = dispositionDigestPresence(rec.Digests)
	out.RecordedAt = rec.Timestamps.RecordedAt
	out.ProducerCount = 1
	return out
}

func dispositionCompletenessSeverity(completeness string) int {
	switch completeness {
	case disposition.CompletenessComplete:
		return 4
	case disposition.CompletenessAbandoned:
		return 3
	case disposition.CompletenessPartial:
		return 2
	case disposition.CompletenessFailed:
		return 1
	default:
		return 0 // unknown / unrecognized is fail-closed
	}
}

// dispositionSummaryAggregate reports the most severe completeness of all
// loaded records for one output revision. Like the assessment aggregate it
// omits single-record identity/subject fields because no one record describes
// the revision, and it unions blocking codes and digest-presence evidence.
func dispositionSummaryAggregate(records []*disposition.Record) *client.DispositionSummary {
	if len(records) == 0 {
		return nil
	}
	if len(records) == 1 {
		return dispositionSummaryFromRecord(records[0])
	}
	sorted := append([]*disposition.Record{}, records...)
	sort.Slice(sorted, func(i, j int) bool {
		si, sj := dispositionCompletenessSeverity(sorted[i].Completeness), dispositionCompletenessSeverity(sorted[j].Completeness)
		if si != sj {
			return si < sj
		}
		ji, jj := dispositionRecordJobID(sorted[i]), dispositionRecordJobID(sorted[j])
		if ji != jj {
			return ji < jj
		}
		return sorted[i].FileName() < sorted[j].FileName()
	})
	worst := sorted[0]
	out := dispositionSummaryEmpty(client.DispositionOriginPersisted, worst.Ownership, false, worst.Repo, worst.OutputCommit)
	out.Available = true
	out.Persisted = true
	out.Completeness = worst.Completeness
	out.State = worst.Execution.State
	out.Outcome = worst.Execution.Outcome
	out.Source = worst.Source
	out.Reason = client.DispositionReason{Code: worst.Reason.Code, Message: worst.Reason.Message}
	out.PublicationOutcome = worst.Publication.Outcome
	out.OutputCommitLifecycle = worst.Publication.OutputCommitLifecycle
	out.QualityEvidenceState = worst.Quality.EvidenceState
	out.Digests = dispositionDigestPresence(worst.Digests)
	out.RecordedAt = worst.Timestamps.RecordedAt
	out.ProducerCount = len(sorted)

	seen := map[string]bool{}
	var blocking []string
	for _, rec := range sorted {
		if rec.Ownership == disposition.OwnershipManual {
			continue
		}
		out.Required = true
		out.Ownership = disposition.OwnershipManaged
	}
	if out.Ownership == "" {
		out.Ownership = disposition.OwnershipManual
	}
	for _, rec := range sorted {
		for _, code := range rec.BlockingReasons {
			if code == "" || seen[code] {
				continue
			}
			seen[code] = true
			blocking = append(blocking, code)
		}
		dg := dispositionDigestPresence(rec.Digests)
		out.Digests.Present = out.Digests.Present || dg.Present
		out.Digests.Commit = out.Digests.Commit || dg.Commit
		out.Digests.Job = out.Digests.Job || dg.Job
		out.Digests.Manifest = out.Digests.Manifest || dg.Manifest
		out.Digests.QualityReport = out.Digests.QualityReport || dg.QualityReport
		out.Digests.ProtectedMirror = out.Digests.ProtectedMirror || dg.ProtectedMirror
		out.Digests.Assessment = out.Digests.Assessment || dg.Assessment
		out.Digests.PipelineVersion = out.Digests.PipelineVersion || dg.PipelineVersion
		out.Digests.ArtifactManifest = out.Digests.ArtifactManifest || dg.ArtifactManifest
		out.Digests.Bindings = out.Digests.Bindings || dg.Bindings
	}
	if blocking == nil {
		blocking = []string{}
	}
	sort.Strings(blocking)
	out.BlockingReasons = blocking
	return out
}

func dispositionSummaryIssues(issues []promotionDispositionIssue) []client.DispositionIssue {
	if len(issues) == 0 {
		return nil
	}
	n := len(issues)
	if n > dispositionSurfaceMaxIssues {
		n = dispositionSurfaceMaxIssues
	}
	out := make([]client.DispositionIssue, 0, n)
	for _, issue := range issues[:n] {
		out = append(out, client.DispositionIssue{
			ProducerJobID: issue.JobID,
			Code:          issue.Code,
			Message:       issue.Reason,
		})
	}
	return out
}

func dispositionSummaryUnavailable(repo, outputCommit, ownership string, required bool, producerJobID, pipeline string, issues []promotionDispositionIssue) *client.DispositionSummary {
	out := dispositionSummaryEmpty(client.DispositionOriginUnavailable, ownership, required, repo, outputCommit)
	out.Completeness = disposition.CompletenessUnknown
	out.State = disposition.StateUnknown
	out.Outcome = "unknown"
	out.Source = "missing"
	out.ProducerJobID = producerJobID
	out.Pipeline = pipeline
	if ownership == client.DispositionOwnershipManaged {
		out.ProducerKind = disposition.ProducerJob
	}
	out.Issues = dispositionSummaryIssues(issues)
	if len(issues) > 0 {
		first := issues[0]
		out.Reason = client.DispositionReason{Code: first.Code, Message: first.Reason}
	}
	seen := map[string]bool{}
	var blocking []string
	for _, issue := range issues {
		if issue.Code == "" || seen[issue.Code] {
			continue
		}
		seen[issue.Code] = true
		blocking = append(blocking, issue.Code)
	}
	sort.Strings(blocking)
	if blocking == nil {
		blocking = []string{}
	}
	out.BlockingReasons = blocking
	return out
}

func dispositionSummaryMissing(repo, outputCommit, producerJobID, pipeline string, pipelineVersion int, manualRun, jobRecordAvailable bool) *client.DispositionSummary {
	out := dispositionSummaryEmpty(client.DispositionOriginMissing, client.DispositionOwnershipManaged, true, repo, outputCommit)
	out.Completeness = disposition.CompletenessUnknown
	out.State = disposition.StateMissing
	out.Outcome = "unknown"
	out.Source = "missing"
	out.ProducerKind = disposition.ProducerJob
	out.ProducerJobID = producerJobID
	out.Pipeline = pipeline
	out.PipelineVersion = pipelineVersion
	out.ManualRun = manualRun
	out.Reason = client.DispositionReason{
		Code:    dispositionSurfaceMissingCode,
		Message: "required durable producer disposition is missing for managed output revision",
	}
	blocking := []string{dispositionSurfaceMissingCode}
	if !jobRecordAvailable && producerJobID != "" {
		blocking = append(blocking, dispositionSurfaceRecordDeletedCode, dispositionSurfaceProducerStateMissing)
	}
	sort.Strings(blocking)
	out.BlockingReasons = blocking
	return out
}

func dispositionSummaryManual(repo, outputCommit string) *client.DispositionSummary {
	out := dispositionSummaryEmpty(client.DispositionOriginManual, client.DispositionOwnershipManual, false, repo, outputCommit)
	out.Completeness = disposition.CompletenessUnknown
	out.State = disposition.StateUnknown
	out.Outcome = "unknown"
	out.Reason = client.DispositionReason{
		Code:    dispositionSurfaceManualCode,
		Message: "revision has no managed producer; no producer disposition is required",
	}
	return out
}

func dispositionSurfaceManagedCommit(cm client.Commit) bool {
	return cm.ManagedJobID != "" || cm.ManagedPipeline != "" || cm.Lifecycle != ""
}

// dispositionSummaryForCommit returns the read-only disposition summary for a
// commit record. It is used by commit inspection and explain commit.
func (d *daemon) dispositionSummaryForCommit(cm client.Commit) *client.DispositionSummary {
	if d == nil || strings.TrimSpace(cm.ID) == "" {
		return nil
	}
	scan := d.scanPromotionDispositions(cm.Repo, cm.ID)
	managed := dispositionSurfaceManagedCommit(cm) || scan.Managed
	ownership := client.DispositionOwnershipManual
	if managed {
		ownership = client.DispositionOwnershipManaged
	}
	if len(scan.Issues) > 0 {
		out := dispositionSummaryUnavailable(cm.Repo, cm.ID, ownership, managed, cm.ManagedJobID, cm.ManagedPipeline, scan.Issues)
		out.ProducerCount = len(scan.Valid)
		return out
	}
	if len(scan.Valid) == 1 || len(scan.Valid) > 1 {
		return dispositionSummaryAggregate(scan.Valid)
	}
	if managed {
		jobAvailable := true
		if cm.ManagedJobID != "" {
			if _, err := d.loadJobRec(cm.ManagedJobID); err != nil {
				jobAvailable = false
			}
		}
		return dispositionSummaryMissing(cm.Repo, cm.ID, cm.ManagedJobID, cm.ManagedPipeline, 0, false, jobAvailable)
	}
	return dispositionSummaryManual(cm.Repo, cm.ID)
}

// dispositionSummaryForJobRec returns the job-specific read-only disposition
// summary for a terminal job that produced an output revision. Non-terminal
// jobs and zero-output jobs return nil (no terminal disposition expected).
func (d *daemon) dispositionSummaryForJobRec(rec *jobRec) *client.DispositionSummary {
	if d == nil || rec == nil || rec.OutputCommit == "" || !terminalJobState(rec.State) {
		return nil
	}
	cmRec, err := d.store.LoadCommitByID(rec.OutputCommit)
	if err != nil {
		return nil
	}
	cm := cmRec.Commit()
	scan := d.scanPromotionDispositions(cm.Repo, rec.OutputCommit)
	issues := scan.issuesForJob(rec.ID)
	recs := scan.validForJob(rec.ID)
	if len(issues) > 0 {
		out := dispositionSummaryUnavailable(cm.Repo, rec.OutputCommit, client.DispositionOwnershipManaged, true, rec.ID, rec.Pipeline, issues)
		out.PipelineVersion = rec.Version
		out.ManualRun = rec.Manual
		out.ProducerCount = len(recs)
		return out
	}
	if len(recs) == 1 {
		return dispositionSummaryFromRecord(recs[0])
	}
	if len(recs) > 1 {
		// The scanner normally converts duplicate/conflicting producers into
		// explicit issues; keep this branch fail-closed if that ever changes.
		issue := promotionDispositionIssue{
			JobID:  rec.ID,
			Code:   dispositionSurfaceConflictCode,
			Reason: "multiple durable producer dispositions exist for this producer",
		}
		out := dispositionSummaryUnavailable(cm.Repo, rec.OutputCommit, client.DispositionOwnershipManaged, true, rec.ID, rec.Pipeline, []promotionDispositionIssue{issue})
		out.PipelineVersion = rec.Version
		out.ManualRun = rec.Manual
		out.ProducerCount = len(recs)
		return out
	}
	return dispositionSummaryMissing(cm.Repo, rec.OutputCommit, rec.ID, rec.Pipeline, rec.Version, rec.Manual, true)
}

// dispositionSummaryForCommitRec is a convenience wrapper for explain code
// that already holds the durable commit record.
func (d *daemon) dispositionSummaryForCommitRec(rec *store.CommitRec) *client.DispositionSummary {
	if rec == nil {
		return nil
	}
	return d.dispositionSummaryForCommit(rec.Commit())
}
