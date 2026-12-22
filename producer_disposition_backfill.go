package main

// Bounded, resumable, idempotent backfill for durable producer dispositions.
//
// Historical managed output commits created before settlement wrote
// dispositions are derived from the surviving job record, commit record,
// revision assessment, protected quality report, and quality evidence. The
// backfill is intentionally not run synchronously over the whole history at
// daemon startup: the operator invokes bounded batches (sandman dispositions
// backfill) and the daemon persists a cursor between passes. Existing valid
// records are verified and never rewritten; unsupported newer schema versions
// and corrupt records are reported and left untouched; manual/unmanaged
// commits are never given fabricated producer records; and unknown evidence
// is always written as an explicit fail-closed unknown disposition.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/disposition"
	"sandman/internal/quality"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

const (
	dispositionBackfillSchemaVersion  = 1
	dispositionBackfillFormat         = "sandman.disposition-backfill-progress"
	dispositionBackfillDefaultLimit   = 100
	dispositionBackfillMaxLimit       = 1000
	dispositionBackfillMaxIssueReport = 50
)

type dispositionBackfillProgress struct {
	SchemaVersion int                               `json:"schemaVersion"`
	Format        string                            `json:"format"`
	Cursor        *client.DispositionBackfillCursor `json:"cursor,omitempty"`
}

func (d *daemon) dispositionBackfillProgressPath() string {
	if d == nil || strings.TrimSpace(d.state) == "" {
		return ""
	}
	return filepath.Join(d.dispositionsRoot(), ".backfill-progress.json")
}

func (d *daemon) loadDispositionBackfillProgress() (*dispositionBackfillProgress, error) {
	path := d.dispositionBackfillProgressPath()
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("disposition backfill: read progress: %w", err)
	}
	var p dispositionBackfillProgress
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("disposition backfill: progress is corrupt: %w", err)
	}
	if p.SchemaVersion != dispositionBackfillSchemaVersion || p.Format != dispositionBackfillFormat {
		return nil, fmt.Errorf("disposition backfill: unsupported progress schemaVersion %d", p.SchemaVersion)
	}
	return &p, nil
}

func (d *daemon) saveDispositionBackfillProgress(cursor *client.DispositionBackfillCursor) error {
	if d == nil || strings.TrimSpace(d.state) == "" {
		return nil
	}
	if cursor == nil {
		return d.clearDispositionBackfillProgress()
	}
	p := dispositionBackfillProgress{
		SchemaVersion: dispositionBackfillSchemaVersion,
		Format:        dispositionBackfillFormat,
		Cursor:        cursor,
	}
	b, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("disposition backfill: encode progress: %w", err)
	}
	b = append(b, '\n')
	root := d.dispositionsRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("disposition backfill: create dispositions root: %w", err)
	}
	path := d.dispositionBackfillProgressPath()
	tmp, err := os.CreateTemp(root, ".tmp-backfill-progress-*")
	if err != nil {
		return fmt.Errorf("disposition backfill: create progress temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("disposition backfill: chmod progress temp: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("disposition backfill: write progress temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("disposition backfill: sync progress temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("disposition backfill: close progress temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("disposition backfill: commit progress: %w", err)
	}
	return nil
}

func (d *daemon) clearDispositionBackfillProgress() error {
	path := d.dispositionBackfillProgressPath()
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("disposition backfill: clear progress: %w", err)
	}
	return nil
}

// listDispositionBackfillCandidates returns every repository commit record in
// deterministic (repo, commit id) order. Only file names are collected here;
// commit contents are read lazily within the bounded batch.
func (d *daemon) listDispositionBackfillCandidates() ([]client.DispositionBackfillCursor, error) {
	reposDir := ""
	if d != nil && d.store != nil {
		reposDir = d.store.Dir()
	} else if d != nil {
		reposDir = filepath.Join(d.state, stateinventory.RootRepos)
	}
	repoEntries, err := os.ReadDir(reposDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("disposition backfill: read repos: %w", err)
	}
	repos := make([]string, 0, len(repoEntries))
	for _, e := range repoEntries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || !storeValidJobID(e.Name()) {
			continue
		}
		repos = append(repos, e.Name())
	}
	sort.Strings(repos)
	var out []client.DispositionBackfillCursor
	for _, repo := range repos {
		commitsDir := filepath.Join(reposDir, repo, "commits")
		entries, err := os.ReadDir(commitsDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("disposition backfill: read commits for %s: %w", repo, err)
		}
		ids := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			id := strings.TrimSuffix(e.Name(), ".json")
			if !storeValidJobID(id) {
				continue
			}
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			out = append(out, client.DispositionBackfillCursor{Repo: repo, CommitID: id})
		}
	}
	return out, nil
}

func dispositionBackfillCursorCompare(a, b client.DispositionBackfillCursor) int {
	if a.Repo != b.Repo {
		if a.Repo < b.Repo {
			return -1
		}
		return 1
	}
	if a.CommitID < b.CommitID {
		return -1
	}
	if a.CommitID > b.CommitID {
		return 1
	}
	return 0
}

func dispositionCommitIsManaged(cm *store.CommitRec) bool {
	if cm == nil {
		return false
	}
	return cm.ManagedJobID != "" || cm.ManagedPipeline != "" || cm.Lifecycle != ""
}

func dispositionCommitIsOpen(cm *store.CommitRec) bool {
	if cm == nil {
		return false
	}
	if client.IsTerminalManagedLifecycle(cm.Lifecycle) {
		return false
	}
	return !cm.Finished
}

// dispositionLifecycleFromCommit maps the authoritative commit record to the
// disposition publication lifecycle vocabulary. Discarded is compatibility
// equivalent to abandoned for a producer disposition.
func dispositionLifecycleFromCommit(cm *store.CommitRec) string {
	if cm == nil {
		return ""
	}
	switch cm.Lifecycle {
	case client.CommitLifecycleFinished:
		return disposition.LifecycleFinished
	case client.CommitLifecycleAbandoned:
		return disposition.LifecycleAbandoned
	case client.CommitLifecycleRetained:
		return disposition.LifecycleRetained
	case client.CommitLifecycleDiscarded:
		return disposition.LifecycleAbandoned
	case "":
		if cm.Finished {
			return disposition.LifecycleFinished
		}
	}
	return ""
}

// dispositionBackfillOptions is the internal bounded-pass request.
type dispositionBackfillOptions struct {
	Limit       int
	DryRun      bool
	ResetCursor bool
}

// backfillProducerDispositions performs one bounded, resumable backfill pass.
// It never scans unbounded history in one call and never rewrites a sealed
// disposition. Per-record conflicts/errors are reported in Issues and do not
// abort the pass; write failures stop the pass before advancing the cursor so
// the next invocation retries the same record.
func (d *daemon) backfillProducerDispositions(ctx context.Context, opts dispositionBackfillOptions) (client.DispositionBackfillResult, error) {
	result := client.DispositionBackfillResult{
		SchemaVersion: client.DispositionBackfillSchemaVersion,
		DryRun:        opts.DryRun,
		Issues:        []client.DispositionBackfillIssue{},
	}
	if d == nil || strings.TrimSpace(d.state) == "" || d.store == nil {
		return result, fmt.Errorf("disposition backfill: daemon state is unavailable")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = dispositionBackfillDefaultLimit
	}
	if limit > dispositionBackfillMaxLimit {
		limit = dispositionBackfillMaxLimit
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.ResetCursor && !opts.DryRun {
		if err := d.clearDispositionBackfillProgress(); err != nil {
			return result, err
		}
	}
	var cursor *client.DispositionBackfillCursor
	if opts.ResetCursor {
		cursor = nil
	} else {
		progress, err := d.loadDispositionBackfillProgress()
		if err != nil {
			return result, err
		}
		if progress != nil {
			cursor = progress.Cursor
		}
	}

	candidates, err := d.listDispositionBackfillCandidates()
	if err != nil {
		return result, err
	}
	start := 0
	if cursor != nil {
		start = sort.Search(len(candidates), func(i int) bool {
			return dispositionBackfillCursorCompare(candidates[i], *cursor) > 0
		})
	}
	addedIssues := 0
	addIssue := func(issue client.DispositionBackfillIssue) {
		result.IssueCount++
		if addedIssues < dispositionBackfillMaxIssueReport {
			result.Issues = append(result.Issues, issue)
			addedIssues++
		}
	}

	lastCursor := cursor
	done := true
	for i := start; i < len(candidates); i++ {
		if result.Scanned >= limit {
			done = false
			break
		}
		if err := ctx.Err(); err != nil {
			done = false
			break
		}
		cand := candidates[i]
		result.Scanned++
		cm, lerr := d.store.LoadCommit(cand.Repo, cand.CommitID)
		if lerr != nil {
			addIssue(client.DispositionBackfillIssue{
				Repo: cand.Repo, CommitID: cand.CommitID, Code: "commit_unreadable",
				Message: "commit record is unreadable: " + assessmentBounded(lerr.Error(), 256),
			})
			cp := cand
			lastCursor = &cp
			continue
		}
		if cm.ID == "" {
			cm.ID = cand.CommitID
		}
		if cm.Repo == "" {
			cm.Repo = cand.Repo
		}
		if !dispositionCommitIsManaged(cm) {
			result.Unmanaged++
			cp := cand
			lastCursor = &cp
			continue
		}
		result.Managed++
		if dispositionCommitIsOpen(cm) {
			// Open managed commits are converged by crash-recovery
			// reconciliation; never seal a guess for an unfinished revision.
			result.Skipped++
			cp := cand
			lastCursor = &cp
			continue
		}

		outcome, issues, stop := d.backfillManagedCommit(cand.Repo, cm, cm.ID, opts.DryRun)
		switch outcome {
		case dispositionBackfillOutcomeCreated:
			result.Created++
		case dispositionBackfillOutcomeUnknown:
			result.Created++
			result.Unknown++
		case dispositionBackfillOutcomeExisting:
			result.Existing++
		case dispositionBackfillOutcomeSkipped:
			result.Skipped++
		}
		for _, issue := range issues {
			switch issue.Code {
			case "producer_disposition_conflict", "producer_disposition_schema_unsupported",
				"producer_disposition_unreadable", "producer_disposition_mismatch":
				result.Conflicts++
			}
			if issue.Code != "" {
				addIssue(issue)
			}
		}
		if stop {
			done = false
			break
		}
		cp := cand
		lastCursor = &cp
	}
	if start+result.Scanned >= len(candidates) {
		done = true
	}
	// Remaining counts uninspected commit records after the last inspected one.
	if done {
		result.Remaining = 0
	} else {
		remaining := len(candidates) - (start + result.Scanned)
		if remaining < 0 {
			remaining = 0
		}
		result.Remaining = remaining
	}
	result.Done = done
	if !done && lastCursor != nil {
		next := *lastCursor
		result.Next = &next
		if !opts.DryRun {
			if err := d.saveDispositionBackfillProgress(&next); err != nil {
				return result, err
			}
		}
	} else if done && !opts.DryRun {
		if err := d.clearDispositionBackfillProgress(); err != nil {
			return result, err
		}
	}
	return result, nil
}

type dispositionBackfillOutcome int

const (
	dispositionBackfillOutcomeExisting dispositionBackfillOutcome = iota
	dispositionBackfillOutcomeCreated
	dispositionBackfillOutcomeUnknown
	dispositionBackfillOutcomeSkipped
	dispositionBackfillOutcomeConflict
)

// backfillManagedCommit handles one managed output commit. stop is true when
// a write failed and the cursor must not advance past this commit.
func (d *daemon) backfillManagedCommit(repo string, cm *store.CommitRec, commitID string, dryRun bool) (dispositionBackfillOutcome, []client.DispositionBackfillIssue, bool) {
	if cm == nil || !storeValidJobID(repo) || !storeValidJobID(commitID) {
		return dispositionBackfillOutcomeConflict, []client.DispositionBackfillIssue{{
			Repo: repo, CommitID: commitID, Code: "producer_disposition_mismatch",
			Message: "managed commit has an invalid repository or commit identity",
		}}, false
	}
	jobID := cm.ManagedJobID
	if jobID != "" && !storeValidJobID(jobID) {
		return dispositionBackfillOutcomeConflict, []client.DispositionBackfillIssue{{
			Repo: repo, CommitID: commitID, JobID: jobID, Code: "producer_disposition_mismatch",
			Message: "managed commit job id is not path-safe",
		}}, false
	}
	producerJobID := jobID
	if producerJobID == "" {
		producerJobID = "unknown"
	}

	existing, existingRaw, lerr := d.loadJobProducerDisposition(repo, commitID, producerJobID)
	if lerr == nil {
		issues := []client.DispositionBackfillIssue{}
		// Verify job anchors if the job record survives.
		if jobID != "" {
			if jobRec, jerr := d.loadJobRec(jobID); jerr == nil {
				if jobRec.DispositionID != "" && jobRec.DispositionID != existing.ID {
					issues = append(issues, client.DispositionBackfillIssue{
						Repo: repo, CommitID: commitID, JobID: jobID, Code: "producer_disposition_conflict",
						Message: "job dispositionId anchor does not match the sealed disposition record",
					})
				}
				if jobRec.DispositionHash != "" && jobRec.DispositionHash != existing.RecordHash {
					issues = append(issues, client.DispositionBackfillIssue{
						Repo: repo, CommitID: commitID, JobID: jobID, Code: "producer_disposition_conflict",
						Message: "job dispositionHash anchor does not match the sealed disposition record",
					})
				}
			}
		}
		// If the record is a backfill/settlement record, detect classifier
		// drift without ever rewriting the existing sealed bytes.
		if existing.Source == disposition.SourceBackfill || existing.Source == disposition.SourceSettlement {
			if derived, ok, derr := d.deriveManagedCommitDisposition(repo, cm, producerJobID, existing.Source); derr == nil && ok && derived != nil {
				if derived.ID != existing.ID || derived.RecordHash != existing.RecordHash {
					issues = append(issues, client.DispositionBackfillIssue{
						Repo: repo, CommitID: commitID, JobID: producerJobID, Code: "producer_disposition_conflict",
						Message: "existing sealed disposition differs from the derived record; keeping the existing write-once record",
					})
				}
			}
		}
		_ = existingRaw
		if len(issues) > 0 {
			return dispositionBackfillOutcomeExisting, issues, false
		}
		return dispositionBackfillOutcomeExisting, nil, false
	} else if !errors.Is(lerr, os.ErrNotExist) {
		code, _ := classifyDispositionDecodeError(lerr)
		if code == "" {
			code = "producer_disposition_unreadable"
		}
		return dispositionBackfillOutcomeConflict, []client.DispositionBackfillIssue{{
			Repo: repo, CommitID: commitID, JobID: producerJobID, Code: code,
			Message: "existing disposition is " + dispositionBackfillIssueMessage(code) + "; left untouched",
		}}, false
	}

	rec, ok, issues := d.deriveManagedCommitDispositionOutcome(repo, cm, producerJobID)
	if !ok || rec == nil {
		return dispositionBackfillOutcomeSkipped, issues, false
	}
	if dryRun {
		if rec.Completeness == disposition.CompletenessUnknown {
			return dispositionBackfillOutcomeUnknown, issues, false
		}
		return dispositionBackfillOutcomeCreated, issues, false
	}
	if _, serr := d.saveProducerDisposition(rec); serr != nil {
		code := "producer_disposition_write_failed"
		if errors.Is(serr, errDispositionConflict) {
			code = "producer_disposition_conflict"
		}
		issues = append(issues, client.DispositionBackfillIssue{
			Repo: repo, CommitID: commitID, JobID: producerJobID, Code: code,
			Message: assessmentBounded(serr.Error(), 256),
		})
		if errors.Is(serr, errDispositionConflict) {
			// The sealed record won a race; advancing is safe.
			return dispositionBackfillOutcomeConflict, issues, false
		}
		return dispositionBackfillOutcomeConflict, issues, true
	}
	if rec.Completeness == disposition.CompletenessUnknown {
		return dispositionBackfillOutcomeUnknown, issues, false
	}
	return dispositionBackfillOutcomeCreated, issues, false
}

func dispositionBackfillIssueMessage(code string) string {
	switch code {
	case "producer_disposition_schema_unsupported":
		return "an unsupported newer schemaVersion/format (refused, never overwritten)"
	case "producer_disposition_mismatch":
		return "invalid or mismatched (refused, never overwritten)"
	default:
		return "unreadable or corrupt (refused, never overwritten)"
	}
}

// deriveManagedCommitDispositionOutcome returns the disposition for one
// managed commit using surviving job/assessment/quality/commit evidence.
func (d *daemon) deriveManagedCommitDispositionOutcome(repo string, cm *store.CommitRec, jobID string) (*disposition.Record, bool, []client.DispositionBackfillIssue) {
	rec, ok, issues, err := d.deriveManagedCommitDispositionWithIssues(repo, cm, jobID)
	if err != nil {
		issue := client.DispositionBackfillIssue{
			Repo: repo, CommitID: cm.ID, JobID: jobID, Code: "evidence_unknown",
			Message: assessmentBounded(err.Error(), 256),
		}
		// Evidence contradictions/unreadability fall back to an explicit
		// unknown disposition rather than omitting the record.
		unknown, uerr := d.newBackfillUnknownDisposition(repo, cm, jobID, "evidence_unknown",
			"producer evidence could not be derived deterministically", []string{"evidence_unknown", "producer_disposition_unknown"})
		if uerr != nil {
			return nil, false, append(issues, issue)
		}
		return unknown, true, append(issues, issue)
	}
	if !ok || rec == nil {
		return nil, false, issues
	}
	return rec, true, issues
}

// deriveManagedCommitDisposition returns the derived record for comparison.
func (d *daemon) deriveManagedCommitDisposition(repo string, cm *store.CommitRec, jobID, source string) (*disposition.Record, bool, error) {
	rec, ok, issues, err := d.deriveManagedCommitDispositionWithIssues(repo, cm, jobID)
	if err != nil {
		return nil, false, err
	}
	if len(issues) > 0 || !ok || rec == nil {
		return nil, ok, nil
	}
	if source != "" && rec.Source != source {
		// Re-seal with the existing record's source so settlement/backfill
		// records produced from identical evidence compare byte-identically.
		rec.Source = source
		rec.Normalize()
		if err := rec.Seal(); err != nil {
			return nil, false, err
		}
		if err := disposition.Validate(rec); err != nil {
			return nil, false, err
		}
	}
	return rec, true, nil
}

func (d *daemon) deriveManagedCommitDispositionWithIssues(repo string, cm *store.CommitRec, jobID string) (*disposition.Record, bool, []client.DispositionBackfillIssue, error) {
	if cm == nil {
		return nil, false, nil, fmt.Errorf("missing commit record")
	}
	if jobID == "unknown" {
		// Legacy managed commit with no managedJobId.
		unknown, err := d.newBackfillUnknownDisposition(repo, cm, jobID, "producer_record_deleted",
			"producing job record is missing and no terminal producer evidence survives",
			[]string{"producer_disposition_unknown", "producer_record_deleted"})
		return unknown, true, nil, err
	}
	jobRec, jerr := d.loadJobRec(jobID)
	switch {
	case jerr == nil:
		if !terminalJobState(jobRec.State) {
			return nil, false, nil, nil
		}
		clone := cloneJobForDisposition(jobRec)
		if clone.OutputCommit == "" {
			clone.OutputCommit = cm.ID
		}
		if clone.OutputCommit != cm.ID {
			unknown, err := d.newBackfillUnknownDisposition(repo, cm, jobID, "evidence_unknown",
				"producing job record output commit does not match the managed output commit",
				[]string{"evidence_unknown", "producer_disposition_unknown"})
			return unknown, true, nil, err
		}
		applyBackfillCommitLifecycleFallback(&clone, cm)
		clone.manifestFromDurableOnly = true
		if clone.Pipeline == "" && cm.ManagedPipeline != "" {
			clone.Pipeline = cm.ManagedPipeline
		}
		rec, err := d.buildProducerDispositionRecordSource(&clone, disposition.SourceBackfill, false)
		if err != nil {
			return nil, false, nil, err
		}
		return &rec, true, nil, nil
	case !errors.Is(jerr, os.ErrNotExist):
		unknown, err := d.newBackfillUnknownDisposition(repo, cm, jobID, "evidence_unknown",
			"producing job record is unreadable", []string{"evidence_unknown", "producer_disposition_unknown"})
		return unknown, true, nil, err
	}

	// Producing job record is missing. Derive only provable negative
	// evidence from an assessment or protected quality report; never infer
	// a complete disposition without the job record.
	var evidenceUnreadable bool
	acq := d.acquireRevisionAssessment(producerAssessmentSubject{
		JobID:        jobID,
		OutputCommit: cm.ID,
	})
	switch acq.Status {
	case revisionAssessmentLoaded:
		rec, err := d.buildBackfillDispositionFromAssessment(repo, cm, acq.Assessment)
		if err != nil {
			return nil, false, nil, err
		}
		return rec, true, nil, nil
	case revisionAssessmentMissing:
	default:
		evidenceUnreadable = true
	}

	if rep, rerr := quality.LoadProtectedReport(d.state, jobID); rerr == nil {
		trusted := qualityReportBackfillTrusted(jobID, cm.ID, rep)
		if trusted {
			if !rep.Passed {
				rec, err := d.buildBackfillDispositionFromQualityReport(repo, cm, jobID, rep)
				if err != nil {
					return nil, false, nil, err
				}
				return rec, true, nil, nil
			}
			// A passing quality report without the producing job record
			// cannot establish a complete producer disposition.
			unknown, err := d.newBackfillUnknownDisposition(repo, cm, jobID, "producer_record_deleted",
				"producing job record is missing; passing quality evidence alone cannot establish a complete producer disposition",
				[]string{"producer_disposition_unknown", "producer_record_deleted"})
			return unknown, true, nil, err
		}
		evidenceUnreadable = true
	} else if !errors.Is(rerr, os.ErrNotExist) {
		evidenceUnreadable = true
	}

	if evidenceUnreadable {
		unknown, err := d.newBackfillUnknownDisposition(repo, cm, jobID, "evidence_unknown",
			"producing job record is missing and surviving producer evidence is unreadable or contradictory",
			[]string{"evidence_unknown", "producer_disposition_unknown", "producer_record_deleted"})
		return unknown, true, nil, err
	}
	unknown, err := d.newBackfillUnknownDisposition(repo, cm, jobID, "producer_record_deleted",
		"producing job record is missing and no terminal producer evidence survives",
		[]string{"producer_disposition_unknown", "producer_record_deleted"})
	return unknown, true, nil, err
}

// applyBackfillCommitLifecycleFallback supplies publication/lifecycle evidence
// from the authoritative commit record for legacy job records that predate
// the structured outcome dimension. Explicit job outcomes are preserved.
func applyBackfillCommitLifecycleFallback(rec *jobRec, cm *store.CommitRec) {
	if rec == nil || cm == nil {
		return
	}
	if rec.Outcome != nil && (rec.Outcome.Publication != "" || rec.Outcome.OutputCommitLifecycle != "") {
		return
	}
	lifecycle := dispositionLifecycleFromCommit(cm)
	var pub, lc string
	switch lifecycle {
	case disposition.LifecycleFinished:
		pub, lc = disposition.PubPublished, disposition.LifecycleFinished
	case disposition.LifecycleRetained:
		pub, lc = disposition.PubRetained, disposition.LifecycleRetained
	case disposition.LifecycleAbandoned:
		if rec.Quality != nil && rec.Quality.Quarantined && !rec.Quality.Passed {
			pub = disposition.PubQuarantined
		} else {
			pub = disposition.PubSuppressed
		}
		lc = disposition.LifecycleAbandoned
	default:
		return
	}
	if rec.Outcome == nil {
		rec.Outcome = &client.JobOutcome{SchemaVersion: client.JobOutcomeSchemaVersion}
	}
	if rec.Outcome.Publication == "" {
		rec.Outcome.Publication = pub
	}
	if rec.Outcome.OutputCommitLifecycle == "" {
		rec.Outcome.OutputCommitLifecycle = lc
	}
}

// newBackfillUnknownDisposition builds an explicit fail-closed unknown record.
func (d *daemon) newBackfillUnknownDisposition(repo string, cm *store.CommitRec, jobID, reasonCode, message string, blocking []string) (*disposition.Record, error) {
	if !storeValidJobID(repo) || cm == nil || !storeValidJobID(cm.ID) {
		return nil, fmt.Errorf("producer disposition: invalid subject for unknown record")
	}
	if !storeValidJobID(jobID) {
		jobID = "unknown"
	}
	pipeline := cm.ManagedPipeline
	outputBranch := cm.Branch
	pl := pipeline
	if pl == "" {
		pl = repo
	}
	evidenceState := disposition.StateMissing
	if reasonCode == "evidence_unknown" {
		evidenceState = disposition.StateUnknown
	}
	recordedAt := firstNonEmpty(cm.CreatedAt, cm.LifecycleAt)
	timestampSource := ""
	if recordedAt == "" {
		timestampSource = "unknown"
	}
	bindings := []disposition.Binding{}
	bindingsDigest := dispositionDigestJSON(bindings)
	inputCommits := sortedUniqueCommits(cm.Provenance)
	rec := disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          repo,
		OutputCommit:  cm.ID,
		OutputBranch:  outputBranch,
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind:     disposition.ProducerJob,
			JobID:    jobID,
			Pipeline: pl,
		},
		Execution: disposition.Execution{
			State:   evidenceState,
			Outcome: "unknown",
			Reason:  assessmentBounded(message, 1024),
			Datums:  disposition.Datums{},
		},
		Completeness:    disposition.CompletenessUnknown,
		Reason:          disposition.Reason{Code: reasonCode, Message: assessmentBounded(message, 512)},
		BlockingReasons: sortedBlocking(blocking),
		Publication: disposition.Publication{
			Outcome:               disposition.PubUnknown,
			OutputCommitLifecycle: disposition.LifecycleUnknown,
		},
		Quality: disposition.Quality{
			EvidenceState: disposition.QualityUnknown,
			Required:      true,
			FailedChecks:  []string{},
		},
		Inputs: disposition.Inputs{
			Bindings:       bindings,
			InputCommits:   inputCommits,
			BindingsDigest: bindingsDigest,
		},
		Digests: disposition.Digests{
			Scheme:           disposition.DigestScheme,
			Commit:           dispositionOptString(dispositionCommitDigestValue(cm)),
			Job:              nil,
			Manifest:         nil,
			QualityReport:    nil,
			ProtectedMirror:  nil,
			PipelineVersion:  nil,
			ArtifactManifest: nil,
			Bindings:         dispositionOptString(bindingsDigest),
		},
		Timestamps: disposition.Timestamps{
			CommittedAt: cm.CreatedAt,
			LifecycleAt: cm.LifecycleAt,
			RecordedAt:  recordedAt,
		},
		TimestampSource: timestampSource,
		Source:          disposition.SourceBackfill,
	}
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		return nil, err
	}
	if err := disposition.Validate(&rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func dispositionRecordOptString(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func dispositionRecordCopyString(p *string) *string {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

// buildBackfillDispositionFromAssessment derives a negative (or unknown when
// only a complete classification would result) disposition from a surviving
// immutable revision assessment. It never infers complete without the job.
func (d *daemon) buildBackfillDispositionFromAssessment(repo string, cm *store.CommitRec, a *assessment.Assessment) (*disposition.Record, error) {
	if a == nil || cm == nil {
		return nil, fmt.Errorf("assessment derivation: nil evidence")
	}
	if a.Subject.JobID == "" || !storeValidJobID(a.Subject.JobID) || a.Subject.OutputCommit != cm.ID {
		return nil, fmt.Errorf("assessment derivation: subject does not match managed output commit")
	}
	qualityRec := disposition.Quality{
		EvidenceState:            a.Quality.EvidenceState,
		Required:                 a.Quality.Required,
		Declared:                 a.Quality.Declared,
		PolicyHash:               dispositionRecordCopyString(a.Quality.PolicyHash),
		ReportHash:               dispositionRecordCopyString(a.Quality.ReportHash),
		ReportAvailable:          a.Quality.ReportAvailable,
		ProtectedMirrorAvailable: a.Quality.ProtectedMirrorAvailable,
		FailedChecks:             append([]string{}, a.Quality.FailedChecks...),
	}
	if qualityRec.EvidenceState == "" {
		qualityRec.EvidenceState = disposition.QualityUnknown
	}
	if qualityRec.FailedChecks == nil {
		qualityRec.FailedChecks = []string{}
	}
	if a.Quality.Contract != nil {
		qualityRec.ContractOutcome = a.Quality.Contract.Outcome
	}
	if qualityRec.ReportHash == nil {
		qualityRec.ReportHash = dispositionRecordCopyString(a.Evidence.Digests.QualityReport)
	}
	if qualityRec.ProtectedMirrorAvailable && qualityRec.ReportHash != nil {
		// mirror hash equals report hash when verified at assessment time
	}

	lifecycle := disposition.LifecycleUnknown
	if a.Publication.OutputCommitLifecycle != nil {
		lifecycle = *a.Publication.OutputCommitLifecycle
	} else if l := dispositionLifecycleFromCommit(cm); l != "" {
		lifecycle = l
	}
	pubOutcome := a.Publication.Outcome
	switch pubOutcome {
	case disposition.PubPublished, disposition.PubQuarantined, disposition.PubRetained, disposition.PubSuppressed:
	default:
		pubOutcome = disposition.PubUnknown
	}
	var quarantine *disposition.Quarantine
	if q := a.Publication.Quarantine; q != nil {
		quarantine = &disposition.Quarantine{
			Enabled: q.Enabled, Policy: q.Policy, Attempted: q.Attempted,
			Repository: q.Repository, Branch: q.Branch, PathPrefix: q.PathPrefix,
			Commit: q.Commit, Error: assessmentBounded(q.Error, 512),
		}
	}
	pub := disposition.Publication{
		Outcome:               pubOutcome,
		OutputCommitLifecycle: lifecycle,
		PartialOutputPolicy:   a.PublicationPolicy.PartialOutputPolicy,
		Reason:                assessmentBounded(a.Publication.Reason, 512),
		Quarantine:            quarantine,
	}

	execState := a.Execution.State
	if execState == "" {
		execState = disposition.StateUnknown
	}
	execOutcome := a.Execution.Outcome
	if execOutcome == "" {
		switch execState {
		case disposition.StateSuccess:
			execOutcome = "success"
		case disposition.StateKilled, disposition.StateSkipped:
			execOutcome = "cancelled"
		case disposition.StateFailure:
			if a.Datums.PartialOutput {
				execOutcome = "partial_failure"
			} else {
				execOutcome = "failure"
			}
		default:
			execOutcome = "unknown"
		}
	}
	execution := disposition.Execution{
		State:    execState,
		Outcome:  execOutcome,
		Reason:   assessmentBounded(a.Execution.Reason, 1024),
		TimedOut: a.Execution.TimedOut,
		Datums: disposition.Datums{
			Total: a.Datums.Total, Processed: a.Datums.Processed,
			Recovered: a.Datums.Recovered, Failed: a.Datums.Failed,
			Skipped: a.Datums.Skipped, PartialOutput: a.Datums.PartialOutput,
		},
	}

	bindings := []disposition.Binding{}
	for _, b := range a.Provenance.InputBindings {
		path := append([]int{}, b.Path...)
		if path == nil {
			path = []int{}
		}
		bindings = append(bindings, disposition.Binding{
			Path: path, Key: b.Key, Name: b.Name,
			Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
		})
	}
	bindingsDigest := dispositionDigestJSON(bindings)
	inputCommits := sortedUniqueCommits(a.Provenance.InputCommits)

	qualityReportHash := qualityRec.ReportHash
	var protectedMirror *string
	if qualityRec.ProtectedMirrorAvailable && qualityReportHash != nil {
		protectedMirror = dispositionRecordCopyString(qualityReportHash)
	}
	digests := disposition.Digests{
		Scheme:           disposition.DigestScheme,
		Commit:           dispositionOptString(dispositionCommitDigestValue(cm)),
		Job:              nil,
		Manifest:         dispositionRecordCopyString(a.Evidence.Digests.Manifest),
		QualityReport:    qualityReportHash,
		ProtectedMirror:  protectedMirror,
		AssessmentID:     a.ID,
		AssessmentHash:   a.AssessmentHash,
		PipelineVersion:  dispositionRecordCopyString(a.Evidence.Digests.PipelineVersion),
		ArtifactManifest: dispositionRecordCopyString(a.Evidence.Digests.ArtifactManifest),
		Bindings:         dispositionOptString(bindingsDigest),
	}
	recordedAt := firstNonEmpty(a.Execution.FinishedAt, cm.CreatedAt, cm.LifecycleAt, a.AssessedAt)
	timestampSource := ""
	if recordedAt == "" {
		timestampSource = "unknown"
	}
	timestamps := disposition.Timestamps{
		StartedAt:   a.Execution.StartedAt,
		FinishedAt:  a.Execution.FinishedAt,
		CommittedAt: cm.CreatedAt,
		LifecycleAt: cm.LifecycleAt,
		RecordedAt:  recordedAt,
	}

	synthetic := &jobRec{
		ID: a.Subject.JobID, Pipeline: a.Subject.Pipeline, State: execState,
		Reason: a.Execution.Reason, OutputCommit: cm.ID, TimedOut: a.Execution.TimedOut,
		Processed: a.Datums.Processed, Recovered: a.Datums.Recovered,
		Failed: a.Datums.Failed, Skipped: a.Datums.Skipped,
	}
	completeness, primaryCode, primaryMessage, blocking := classifyDisposition(
		synthetic, qualityRec, pub, a.Datums.PartialOutput, execOutcome)
	if completeness == disposition.CompletenessComplete {
		// Never infer production-ready completeness from an assessment when
		// the producing job record is gone.
		completeness = disposition.CompletenessUnknown
		primaryCode = "producer_record_deleted"
		primaryMessage = "producing job record is missing; assessment evidence cannot establish a complete producer disposition"
		blocking = sortedBlocking([]string{"producer_disposition_unknown", "producer_record_deleted"})
	}

	rec := disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          repo,
		OutputCommit:  cm.ID,
		OutputBranch:  firstNonEmpty(cm.Branch, a.Subject.OutputBranch),
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind:                 disposition.ProducerJob,
			JobID:                a.Subject.JobID,
			Pipeline:             a.Subject.Pipeline,
			PipelineVersion:      a.Subject.PipelineVersion,
			SpecCommit:           a.Subject.SpecCommit,
			ExecutionPlanHash:    a.Subject.ExecutionPlanHash,
			ExecutionIdentityKey: a.Subject.ExecutionIdentityKey,
			ReplayOf:             a.Subject.ReplayOf,
			BackfillID:           a.Subject.BackfillID,
		},
		Execution:       execution,
		Completeness:    completeness,
		Reason:          disposition.Reason{Code: primaryCode, Message: assessmentBounded(primaryMessage, 512)},
		BlockingReasons: blocking,
		Publication:     pub,
		Quality:         qualityRec,
		Inputs: disposition.Inputs{
			Bindings:       bindings,
			InputCommits:   inputCommits,
			BindingsDigest: bindingsDigest,
		},
		Digests:         digests,
		Timestamps:      timestamps,
		TimestampSource: timestampSource,
		Source:          disposition.SourceBackfill,
	}
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		return nil, err
	}
	if err := disposition.Validate(&rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// qualityReportBackfillTrusted verifies that a protected quality report can
// be bound to the managed output commit before its failure outcome is used.
func qualityReportBackfillTrusted(jobID, commitID string, rep quality.Report) bool {
	if rep.JobID != "" && rep.JobID != jobID {
		return false
	}
	if rep.OutputCommit != "" && rep.OutputCommit != commitID {
		return false
	}
	if rep.Contract != nil {
		if rep.Contract.JobID != "" && rep.Contract.JobID != jobID {
			return false
		}
		if rep.Contract.OutputCommit != "" && rep.Contract.OutputCommit != commitID {
			return false
		}
		if rep.Contract.SchemaVersion > quality.ContractSchemaVersion {
			return false
		}
	}
	return quality.VerifyReportContract(rep) == nil
}

// buildBackfillDispositionFromQualityReport derives a fail-closed
// quality-rejected disposition from a protected quality report when the
// producing job record is gone.
func (d *daemon) buildBackfillDispositionFromQualityReport(repo string, cm *store.CommitRec, jobID string, rep quality.Report) (*disposition.Record, error) {
	if cm == nil || !storeValidJobID(jobID) {
		return nil, fmt.Errorf("quality derivation: invalid subject")
	}
	reportHash, err := quality.ReportHash(rep)
	if err != nil {
		return nil, fmt.Errorf("quality derivation: hash report: %w", err)
	}
	contract := rep.Contract
	pipeline := rep.Pipeline
	if pipeline == "" && contract != nil {
		pipeline = contract.Pipeline
	}
	qualityRec := disposition.Quality{
		EvidenceState:            disposition.QualityFailed,
		Required:                 contract != nil && contract.Required,
		Declared:                 true,
		ReportHash:               dispositionOptString(reportHash),
		ReportAvailable:          true,
		ProtectedMirrorAvailable: true,
		FailedChecks:             []string{},
	}
	if rep.Passed {
		qualityRec.EvidenceState = disposition.QualityPassed
	}
	if contract != nil {
		qualityRec.PolicyHash = dispositionOptString(contract.PolicyHash)
		qualityRec.ContractOutcome = contract.Outcome
	}
	seen := map[string]bool{}
	names := []string{}
	for _, fc := range rep.FailedChecks() {
		name := fc.Name
		if name == "" {
			name = "quality"
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	if len(names) == 0 && !rep.Passed {
		names = append(names, "quality")
	}
	sort.Strings(names)
	qualityRec.FailedChecks = names

	lifecycle := dispositionLifecycleFromCommit(cm)
	if lifecycle == "" {
		lifecycle = disposition.LifecycleUnknown
	}
	pubOutcome := disposition.PubUnknown
	if rep.Quarantined || (rep.Quarantine != nil && (rep.Quarantine.Attempted || rep.Quarantine.Commit != "")) {
		pubOutcome = disposition.PubQuarantined
	} else {
		switch lifecycle {
		case disposition.LifecycleFinished:
			pubOutcome = disposition.PubPublished
		case disposition.LifecycleRetained:
			pubOutcome = disposition.PubRetained
		case disposition.LifecycleAbandoned:
			pubOutcome = disposition.PubSuppressed
		}
	}
	var quarantine *disposition.Quarantine
	if q := rep.Quarantine; q != nil {
		quarantine = &disposition.Quarantine{
			Enabled: q.Enabled, Policy: q.Policy, Attempted: q.Attempted,
			Repository: q.Repository, Branch: q.Branch, PathPrefix: q.PathPrefix,
			Commit: q.Commit, Error: assessmentBounded(q.Error, 512),
		}
	}
	pub := disposition.Publication{
		Outcome:               pubOutcome,
		OutputCommitLifecycle: lifecycle,
		Quarantine:            quarantine,
		Reason:                "quality gate rejected the produced revision",
	}
	bindings := []disposition.Binding{}
	bindingsDigest := dispositionDigestJSON(bindings)
	inputCommits := sortedUniqueCommits(cm.Provenance)
	digests := disposition.Digests{
		Scheme:           disposition.DigestScheme,
		Commit:           dispositionOptString(dispositionCommitDigestValue(cm)),
		Job:              nil,
		Manifest:         nil,
		QualityReport:    dispositionOptString(reportHash),
		ProtectedMirror:  dispositionOptString(reportHash),
		PipelineVersion:  nil,
		ArtifactManifest: nil,
		Bindings:         dispositionOptString(bindingsDigest),
	}
	recordedAt := firstNonEmpty(cm.CreatedAt, cm.LifecycleAt)
	timestampSource := ""
	if recordedAt == "" {
		timestampSource = "unknown"
	}
	blocking := []string{"producer_record_deleted", "quality_rejected"}
	if pubOutcome != disposition.PubPublished || lifecycle != disposition.LifecycleFinished {
		blocking = append(blocking, "not_published")
	}
	rec := disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          repo,
		OutputCommit:  cm.ID,
		OutputBranch:  cm.Branch,
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind:     disposition.ProducerJob,
			JobID:    jobID,
			Pipeline: pipeline,
		},
		Execution: disposition.Execution{
			State:   disposition.StateUnknown,
			Outcome: "unknown",
			Reason:  "quality evidence proves the producer output was rejected",
		},
		Completeness:    disposition.CompletenessFailed,
		Reason:          disposition.Reason{Code: "quality_rejected", Message: "quality gate rejected the produced revision"},
		BlockingReasons: sortedBlocking(blocking),
		Publication:     pub,
		Quality:         qualityRec,
		Inputs: disposition.Inputs{
			Bindings:       bindings,
			InputCommits:   inputCommits,
			BindingsDigest: bindingsDigest,
		},
		Digests:         digests,
		Timestamps:      disposition.Timestamps{CommittedAt: cm.CreatedAt, LifecycleAt: cm.LifecycleAt, RecordedAt: recordedAt},
		TimestampSource: timestampSource,
		Source:          disposition.SourceBackfill,
	}
	if contract != nil {
		rec.Producer.PipelineVersion = contract.PipelineVersion
		rec.Producer.SpecCommit = contract.SpecCommit
		rec.Producer.ExecutionPlanHash = contract.ExecutionPlanHash
		rec.Producer.ExecutionIdentityKey = contract.ExecutionIdentityKey
	}
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		return nil, err
	}
	if err := disposition.Validate(&rec); err != nil {
		return nil, err
	}
	return &rec, nil
}
