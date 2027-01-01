package main

// Read-only, bounded producer-disposition diagnostics for operator surfaces
// (health/check/doctor, provenance status, storage). The scan reads durable
// commit records and the immutable dispositions root directly; it never
// writes, repairs, or consults job history listings. Output contains aggregate
// counts, bounded stable samples, safe state-relative paths, and fixed
// remediation text only — never file contents, log bodies, secrets, or
// host-private paths.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/stateinventory"
)

const (
	// dispositionDiagnosticSampleLimit bounds sample observations emitted by
	// health/status diagnostics; aggregate counts remain complete and
	// Truncated records that samples were elided.
	dispositionDiagnosticSampleLimit = 8

	dispositionDiagCodeMissing       = "missing_producer_disposition"
	dispositionDiagCodeUnreadable    = "producer_disposition_unreadable"
	dispositionDiagCodeUnsupported   = "producer_disposition_schema_unsupported"
	dispositionDiagCodeConflict      = "producer_disposition_conflict"
	dispositionDiagCodeMismatch      = "producer_disposition_mismatch"
	dispositionDiagCodeUnknown       = "producer_disposition_unknown"
	dispositionDiagCodeUnavailable   = "producer_disposition_unavailable"
	dispositionDiagSeverityViolation = "violation"
	dispositionDiagSeverityWarning   = "warning"
)

var dispositionDiagnosticRemediations = map[string]client.DispositionRemediation{
	dispositionDiagCodeMissing: {
		Code: "backfill_producer_disposition",
		Hint: "Run `sandman dispositions backfill` (bounded/resumable) or restore authoritative dispositions from a verified backup; never delete job records, commits, or dispositions to silence a finding.",
	},
	dispositionDiagCodeUnreadable: {
		Code: "restore_authoritative_record",
		Hint: "Inspect with `sandman check --deep` and restore the affected sealed disposition record from a verified backup; readers stay fail-closed and never fabricate evidence.",
	},
	dispositionDiagCodeUnsupported: {
		Code: "upgrade_binary_or_restore",
		Hint: "The disposition record was written by a newer schema; use a compatible binary or restore a matching backup. Never downgrade or rewrite it.",
	},
	dispositionDiagCodeConflict: {
		Code: "restore_authoritative_record",
		Hint: "Inspect with `sandman check --deep` and restore the correct sealed disposition record from a verified backup; never choose a more permissive value.",
	},
	dispositionDiagCodeMismatch: {
		Code: "restore_authoritative_record",
		Hint: "Inspect with `sandman check --deep` / `sandman explain commit`; restore authoritative disposition and commit evidence from a verified backup. Promotion stays fail-closed.",
	},
	dispositionDiagCodeUnknown: {
		Code: "review_producer_disposition",
		Hint: "Inspect with `sandman explain commit <id>` or `sandman promote inspect`; restore missing producer evidence and rerun bounded `sandman dispositions backfill` or keep the revision ineligible. Do not delete job history.",
	},
	dispositionDiagCodeUnavailable: {
		Code: "investigate_state_store",
		Hint: "Inspect state permissions and the dispositions root with `sandman check --deep`; do not delete or rewrite disposition records.",
	},
}

type dispositionDiagnosticSummary struct {
	out     client.ProducerDispositionDiagnostics
	remedID map[string]bool
}

func newDispositionDiagnosticSummary() *dispositionDiagnosticSummary {
	return &dispositionDiagnosticSummary{
		out: client.ProducerDispositionDiagnostics{
			Known:        true,
			Samples:      []client.DispositionDiagnosticSample{},
			Remediations: []client.DispositionRemediation{},
		},
		remedID: map[string]bool{},
	}
}

func (s *dispositionDiagnosticSummary) addRemediation(code string) string {
	rem, ok := dispositionDiagnosticRemediations[code]
	if !ok {
		rem = dispositionDiagnosticRemediations[dispositionDiagCodeUnavailable]
	}
	if !s.remedID[rem.Code] {
		s.remedID[rem.Code] = true
		s.out.Remediations = append(s.out.Remediations, rem)
	}
	return rem.Code
}

func (s *dispositionDiagnosticSummary) addSample(sample client.DispositionDiagnosticSample, remediationCode string) {
	sample.Remediation = s.addRemediation(remediationCode)
	if len(sample.Message) > 200 {
		sample.Message = sample.Message[:200]
	}
	if len(s.out.Samples) >= dispositionDiagnosticSampleLimit {
		s.out.Truncated = true
		return
	}
	if !diagnosticSafeSegment(sample.Repo) {
		sample.Repo = ""
	}
	if !diagnosticSafeSegment(sample.JobID) {
		sample.JobID = ""
	}
	if !diagnosticAllHex(sample.OutputCommit, 16) && !diagnosticSafeSegment(sample.OutputCommit) {
		sample.OutputCommit = ""
	}
	s.out.Samples = append(s.out.Samples, sample)
}

// dispositionUnavailableRemediations returns the explicit remediation list
// used when disposition diagnostics could not complete (including budget
// exhaustion): unknown is never reported as healthy/complete.
func dispositionUnavailableRemediations() []client.DispositionRemediation {
	return []client.DispositionRemediation{dispositionDiagnosticRemediations[dispositionDiagCodeUnavailable]}
}

func (s *dispositionDiagnosticSummary) finish() client.ProducerDispositionDiagnostics {
	sort.Slice(s.out.Remediations, func(i, j int) bool {
		return s.out.Remediations[i].Code < s.out.Remediations[j].Code
	})
	sort.SliceStable(s.out.Samples, func(i, j int) bool {
		a, b := s.out.Samples[i], s.out.Samples[j]
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.OutputCommit != b.OutputCommit {
			return a.OutputCommit < b.OutputCommit
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Path < b.Path
	})
	return s.out
}

func diagnosticAllHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// diagnosticSafeSegment accepts a single path-like identifier safe to report
// in a state-relative citation. Anything else is omitted rather than leaked.
func diagnosticSafeSegment(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

func dispositionDiagnosticPath(commitDir, fileName string) string {
	if !diagnosticSafeSegment(commitDir) {
		return ""
	}
	rel := stateinventory.RootDispositions + "/" + commitDir
	if fileName != "" && diagnosticSafeSegment(fileName) {
		rel += "/" + fileName
	}
	return rel
}

func dispositionDiagnosticSeverityForCompleteness(completeness string) int {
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
		return 0
	}
}

func dispositionDiagnosticWorstCompleteness(records []*disposition.Record) string {
	worst := disposition.CompletenessUnknown
	worstSev := 99
	for _, rec := range records {
		if rec == nil {
			continue
		}
		sev := dispositionDiagnosticSeverityForCompleteness(rec.Completeness)
		if sev < worstSev {
			worstSev = sev
			worst = rec.Completeness
		}
	}
	if worstSev == 99 {
		return disposition.CompletenessUnknown
	}
	return worst
}

func dispositionDiagnosticLifecycle(cm *storageCommitAttr) string {
	if cm == nil {
		return disposition.LifecycleUnknown
	}
	if cm.Lifecycle != "" {
		return cm.Lifecycle
	}
	if cm.Finished {
		return disposition.LifecycleFinished
	}
	return disposition.LifecycleOpen
}

// dispositionDiagnosticLifecycleMismatch mirrors the deep-check lifecycle
// cross-check so health/status and deep check agree on exclusions.
func dispositionDiagnosticLifecycleMismatch(rec *disposition.Record, cm *storageCommitAttr) string {
	if rec == nil || cm == nil {
		return ""
	}
	effective := dispositionDiagnosticLifecycle(cm)
	lifecycle := rec.Publication.OutputCommitLifecycle
	if lifecycle != "" && lifecycle != disposition.LifecycleUnknown && lifecycle != effective {
		return "disposition outputCommitLifecycle does not match the commit record lifecycle"
	}
	switch rec.Publication.Outcome {
	case disposition.PubPublished:
		if effective != disposition.LifecycleFinished {
			return "published disposition disagrees with the output commit lifecycle"
		}
	case disposition.PubRetained, disposition.PubQuarantined, disposition.PubSuppressed:
		if effective == disposition.LifecycleFinished {
			return "non-published disposition disagrees with a finished output commit"
		}
	}
	if rec.Completeness == disposition.CompletenessComplete && effective != disposition.LifecycleFinished {
		return "complete disposition disagrees with the output commit lifecycle"
	}
	return ""
}

func dispositionDiagIssueCategory(code string) (field string, remediationCode string) {
	switch code {
	case dispositionDiagCodeUnreadable:
		return "unreadable", dispositionDiagCodeUnreadable
	case dispositionDiagCodeUnsupported:
		return "unsupported", dispositionDiagCodeUnsupported
	case dispositionDiagCodeConflict:
		return "conflict", dispositionDiagCodeConflict
	case dispositionDiagCodeMissing:
		return "missing", dispositionDiagCodeMissing
	default:
		return "mismatch", dispositionDiagCodeMismatch
	}
}

func dispositionDiagIssueMessage(code string) string {
	switch code {
	case dispositionDiagCodeUnreadable:
		return "producer disposition record is unreadable or corrupt; readers stay fail-closed"
	case dispositionDiagCodeUnsupported:
		return "producer disposition schema or format version is unsupported by this binary"
	case dispositionDiagCodeConflict:
		return "conflicting producer disposition records exist for the same output revision"
	case dispositionDiagCodeMissing:
		return "managed output revision has no durable producer disposition; promotion stays fail-closed until backfill or restore"
	default:
		return "producer disposition does not match its output revision, path, or commit lifecycle"
	}
}

// dispositionDiagnostics computes the bounded read-only disposition coverage
// summary for the daemon state directory within the default health scan
// budget.
func (d *daemon) dispositionDiagnostics() client.ProducerDispositionDiagnostics {
	return d.dispositionDiagnosticsWithin(newHealthScanWindow(time.Now().Add(healthScanBudget)))
}

func (d *daemon) dispositionDiagnosticsWithin(budget *healthScanWindow) client.ProducerDispositionDiagnostics {
	s := newDispositionDiagnosticSummary()
	if d == nil || strings.TrimSpace(d.state) == "" {
		s.out.Known = false
		s.addRemediation(dispositionDiagCodeUnavailable)
		return s.finish()
	}
	repoNames, commitsByRepo, complete, err := d.readDispositionCommitMetadata(budget)
	if err != nil || !complete {
		s.out.Known = false
		s.addRemediation(dispositionDiagCodeUnavailable)
		return s.finish()
	}
	// Read the durable job index if present so anchor checks use the
	// lightweight projection instead of loading large job records. A
	// missing/corrupt index is never rebuilt here; the fallback loader
	// handles those rare cases.
	_ = d.jobIndex().LoadReadOnlyWithin(budget.deadline)

	type managedCommit struct {
		repo string
		cm   *storageCommitAttr
	}
	commitsByID := map[string]*storageCommitAttr{}
	var managed []managedCommit
	for _, repo := range repoNames {
		if budget.expired() {
			s.out.Known = false
			s.addRemediation(dispositionDiagCodeUnavailable)
			return s.finish()
		}
		commits := append([]*storageCommitAttr{}, commitsByRepo[repo]...)
		sort.Slice(commits, func(i, j int) bool { return commits[i].ID < commits[j].ID })
		for _, cm := range commits {
			if cm == nil {
				continue
			}
			if !cm.Finished && (cm.Lifecycle == "" || cm.Lifecycle == disposition.LifecycleOpen) {
				continue
			}
			if cm.ID != "" {
				if _, exists := commitsByID[cm.ID]; !exists {
					commitsByID[cm.ID] = cm
				}
			}
			isManaged := cm.ManagedJobID != "" || cm.ManagedPipeline != "" || cm.Lifecycle != ""
			if isManaged {
				managed = append(managed, managedCommit{repo: repo, cm: cm})
			} else if repo != "spec" {
				s.out.Manual++
			}
		}
	}
	sort.Slice(managed, func(i, j int) bool {
		if managed[i].repo != managed[j].repo {
			return managed[i].repo < managed[j].repo
		}
		return managed[i].cm.ID < managed[j].cm.ID
	})

	root := d.dispositionsRoot()
	if entries, rerr := os.ReadDir(root); err != nil {
		if !os.IsNotExist(rerr) {
			s.out.Known = false
			s.out.Unreadable++
			s.addSample(client.DispositionDiagnosticSample{
				Code:     dispositionDiagCodeUnreadable,
				Severity: dispositionDiagSeverityViolation,
				Message:  "producer dispositions root is unreadable",
			}, dispositionDiagCodeUnreadable)
		}
	} else {
		for i, entry := range entries {
			if i%256 == 0 && budget.expired() {
				s.out.Known = false
				s.addRemediation(dispositionDiagCodeUnavailable)
				return s.finish()
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".tmp") {
				continue
			}
			if entry.IsDir() {
				if _, ok := commitsByID[name]; !ok {
					s.out.Dangling++
					s.addSample(client.DispositionDiagnosticSample{
						OutputCommit: name,
						Code:         dispositionDiagCodeMismatch,
						Severity:     dispositionDiagSeverityViolation,
						Path:         dispositionDiagnosticPath(name, ""),
						Message:      "producer disposition directory does not resolve to a durable output commit",
					}, dispositionDiagCodeMismatch)
				}
				continue
			}
			// A stray regular file at the dispositions root is a dangling
			// record, never silently ignored.
			s.out.Dangling++
			s.addSample(client.DispositionDiagnosticSample{
				Code:     dispositionDiagCodeMismatch,
				Severity: dispositionDiagSeverityViolation,
				Path:     dispositionDiagnosticPath("", ""),
				Message:  "producer disposition record is not inside an output-commit directory",
			}, dispositionDiagCodeMismatch)
		}
	}

	for _, mc := range managed {
		if budget.expired() {
			s.out.Known = false
			s.addRemediation(dispositionDiagCodeUnavailable)
			return s.finish()
		}
		s.out.Managed++
		scan := d.scanPromotionDispositions(mc.repo, mc.cm.ID)
		path := dispositionDiagnosticPath(mc.cm.ID, "")
		if len(scan.Valid) == 0 && len(scan.Issues) == 0 {
			s.out.Missing++
			s.addSample(client.DispositionDiagnosticSample{
				Repo:         mc.repo,
				OutputCommit: mc.cm.ID,
				JobID:        mc.cm.ManagedJobID,
				Code:         dispositionDiagCodeMissing,
				Severity:     dispositionDiagSeverityViolation,
				Path:         path,
				Message:      dispositionDiagIssueMessage(dispositionDiagCodeMissing),
			}, dispositionDiagCodeMissing)
			continue
		}

		// Collapse per-record scanner issues to one count per category per
		// managed revision; deterministic issue ordering comes from the
		// scanner.
		issueSeen := map[string]bool{}
		lifecycleSeen := false
		unverified := false
		for _, issue := range scan.Issues {
			field, remedCode := dispositionDiagIssueCategory(issue.Code)
			if issueSeen[field] {
				continue
			}
			issueSeen[field] = true
			unverified = true
			switch field {
			case "unreadable":
				s.out.Unreadable++
			case "unsupported":
				s.out.Unsupported++
			case "conflict":
				s.out.Conflict++
			default:
				s.out.Mismatch++
			}
			s.addSample(client.DispositionDiagnosticSample{
				Repo:         mc.repo,
				OutputCommit: mc.cm.ID,
				JobID:        firstDiagnosticJobID(mc.cm.ManagedJobID, issue.JobID),
				Code:         issue.Code,
				Severity:     dispositionDiagSeverityViolation,
				Path:         dispositionDiagnosticPath(mc.cm.ID, issue.FileName),
				Message:      dispositionDiagIssueMessage(issue.Code),
			}, remedCode)
		}
		if !issueSeen["conflict"] && mc.cm.ManagedJobID != "" {
			var reason string
			if job, ok := d.jobIndex().Lookup(mc.cm.ManagedJobID); ok {
				reason = dispositionDiagnosticJobAnchorConflictFields(job.OutputCommit, job.DispositionID, job.DispositionHash, mc.cm, scan.Valid)
			} else if job, jerr := d.loadJobRec(mc.cm.ManagedJobID); jerr == nil && job != nil {
				reason = dispositionDiagnosticJobAnchorConflict(job, mc.cm, scan.Valid)
			}
			if reason != "" {
				issueSeen["conflict"] = true
				unverified = true
				s.out.Conflict++
				s.addSample(client.DispositionDiagnosticSample{
					Repo:         mc.repo,
					OutputCommit: mc.cm.ID,
					JobID:        mc.cm.ManagedJobID,
					Code:         dispositionDiagCodeConflict,
					Severity:     dispositionDiagSeverityViolation,
					Path:         path,
					Message:      reason,
				}, dispositionDiagCodeConflict)
			}
		}
		for _, rec := range scan.Valid {
			if dispositionDiagnosticLifecycleMismatch(rec, mc.cm) == "" {
				continue
			}
			if !lifecycleSeen {
				lifecycleSeen = true
				unverified = true
				s.out.LifecycleMismatch++
				s.out.Mismatch++
				s.addSample(client.DispositionDiagnosticSample{
					Repo:         mc.repo,
					OutputCommit: mc.cm.ID,
					JobID:        firstDiagnosticJobID(mc.cm.ManagedJobID, dispositionRecordJobID(rec)),
					Code:         dispositionDiagCodeMismatch,
					Severity:     dispositionDiagSeverityViolation,
					Path:         dispositionDiagnosticPath(mc.cm.ID, rec.FileName()),
					Message:      dispositionDiagIssueMessage(dispositionDiagCodeMismatch),
				}, dispositionDiagCodeMismatch)
			}
		}
		if unverified {
			s.out.Unverified++
			continue
		}
		if len(scan.Valid) == 0 {
			// Present directory with no usable records and no scanner issue
			// is still a missing required disposition.
			s.out.Missing++
			s.addSample(client.DispositionDiagnosticSample{
				Repo:         mc.repo,
				OutputCommit: mc.cm.ID,
				JobID:        mc.cm.ManagedJobID,
				Code:         dispositionDiagCodeMissing,
				Severity:     dispositionDiagSeverityViolation,
				Path:         path,
				Message:      dispositionDiagIssueMessage(dispositionDiagCodeMissing),
			}, dispositionDiagCodeMissing)
			continue
		}
		worst := dispositionDiagnosticWorstCompleteness(scan.Valid)
		s.out.Valid++
		switch worst {
		case disposition.CompletenessComplete:
			s.out.Complete++
		case disposition.CompletenessAbandoned:
			s.out.Abandoned++
		case disposition.CompletenessPartial:
			s.out.Partial++
		case disposition.CompletenessFailed:
			s.out.Failed++
		default:
			s.out.Unknown++
			s.addSample(client.DispositionDiagnosticSample{
				Repo:         mc.repo,
				OutputCommit: mc.cm.ID,
				JobID:        firstDiagnosticJobID(mc.cm.ManagedJobID, dispositionRecordJobID(scan.Valid[0])),
				Code:         dispositionDiagCodeUnknown,
				Severity:     dispositionDiagSeverityWarning,
				Path:         dispositionDiagnosticPath(mc.cm.ID, scan.Valid[0].FileName()),
				Message:      "producer disposition is an explicit fail-closed unknown requiring review or backfill",
			}, dispositionDiagCodeUnknown)
		}
	}
	return s.finish()
}

// readDispositionCommitMetadata reads the commit-record fields disposition
// diagnostics needs without decoding the large per-file ops/files arrays.
// It is bounded by the health scan budget.
func (d *daemon) readDispositionCommitMetadata(budget *healthScanWindow) ([]string, map[string][]*storageCommitAttr, bool, error) {
	reposDir := filepath.Join(d.state, stateinventory.RootRepos)
	entries, err := os.ReadDir(reposDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, map[string][]*storageCommitAttr{}, true, nil
		}
		return nil, nil, false, fmt.Errorf("disposition: repos: %w", err)
	}
	var repos []string
	byRepo := map[string][]*storageCommitAttr{}
	for _, e := range entries {
		if budget.expired() {
			return nil, nil, false, nil
		}
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		repos = append(repos, e.Name())
		commitsDir := filepath.Join(reposDir, e.Name(), "commits")
		commits, err := os.ReadDir(commitsDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, nil, false, fmt.Errorf("disposition: repo %s: %w", e.Name(), err)
		}
		for _, ce := range commits {
			if budget.expired() {
				return nil, nil, false, nil
			}
			if ce.IsDir() || !strings.HasSuffix(ce.Name(), ".json") {
				continue
			}
			p := filepath.Join(commitsDir, ce.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, nil, false, fmt.Errorf("disposition: commit %s/%s: %w", e.Name(), ce.Name(), err)
			}
			var rec struct {
				ID              string `json:"id"`
				Repo            string `json:"repo"`
				Branch          string `json:"branch"`
				CreatedAt       string `json:"createdAt,omitempty"`
				Finished        bool   `json:"finished"`
				Lifecycle       string `json:"lifecycle,omitempty"`
				ManagedJobID    string `json:"managedJobId,omitempty"`
				ManagedPipeline string `json:"managedPipeline,omitempty"`
			}
			if err := json.Unmarshal(b, &rec); err != nil {
				return nil, nil, false, fmt.Errorf("disposition: commit %s/%s: %w", e.Name(), ce.Name(), err)
			}
			attr := &storageCommitAttr{
				ID:              rec.ID,
				Repo:            rec.Repo,
				Branch:          rec.Branch,
				CreatedAt:       rec.CreatedAt,
				Finished:        rec.Finished,
				Lifecycle:       rec.Lifecycle,
				ManagedJobID:    rec.ManagedJobID,
				ManagedPipeline: rec.ManagedPipeline,
			}
			if attr.ID == "" {
				attr.ID = strings.TrimSuffix(ce.Name(), ".json")
			}
			if attr.Repo == "" {
				attr.Repo = e.Name()
			}
			if attr.CreatedAt == "" {
				if info, err := ce.Info(); err == nil {
					attr.CreatedAt = info.ModTime().UTC().Format(time.RFC3339Nano)
				}
			}
			byRepo[e.Name()] = append(byRepo[e.Name()], attr)
		}
	}
	sort.Strings(repos)
	return repos, byRepo, true, nil
}

func dispositionDiagnosticJobAnchorConflict(job *jobRec, cm *storageCommitAttr, valid []*disposition.Record) string {
	if job == nil {
		return ""
	}
	return dispositionDiagnosticJobAnchorConflictFields(job.OutputCommit, job.DispositionID, job.DispositionHash, cm, valid)
}

func dispositionDiagnosticJobAnchorConflictFields(outputCommit, dispositionID, dispositionHash string, cm *storageCommitAttr, valid []*disposition.Record) string {
	if cm == nil {
		return ""
	}
	if outputCommit != "" && outputCommit != cm.ID {
		return "producing job record outputCommit does not match the managed output revision"
	}
	if dispositionID == "" && dispositionHash == "" {
		return ""
	}
	if len(valid) == 0 {
		// Unreadable/missing records are reported by their own category;
		// don't double-classify a missing anchor as a conflict.
		return ""
	}
	for _, rec := range valid {
		if rec == nil {
			continue
		}
		if (dispositionID == "" || dispositionID == rec.ID) &&
			(dispositionHash == "" || dispositionHash == rec.RecordHash) {
			return ""
		}
	}
	return "job disposition anchors do not match the sealed disposition record"
}

func firstDiagnosticJobID(commitJobID, issueJobID string) string {
	if diagnosticSafeSegment(issueJobID) {
		return issueJobID
	}
	return commitJobID
}

// dispositionHealthIssues maps the bounded diagnostics summary to warning
// health issues. Manual/unmanaged revisions are intentionally omitted: they
// require no disposition and are never violations. Valid negative dispositions
// (partial/failed/abandoned) are counted in the structured summary but are
// promotion-blocking evidence, not state corruption.
func dispositionHealthIssues(diag client.ProducerDispositionDiagnostics) []client.HealthIssue {
	issues := []client.HealthIssue{}
	add := func(code, msg string) {
		issues = append(issues, client.HealthIssue{Severity: "warning", Code: code, Message: msg})
	}
	if !diag.Known && (diag.Unreadable > 0 || len(diag.Samples) > 0 || len(diag.Remediations) > 0) {
		add(dispositionDiagCodeUnavailable,
			"producer disposition diagnostics could not complete; inspect state permissions and the dispositions root with `sandman check --deep`; do not delete or rewrite records")
	}
	if diag.Missing > 0 {
		add(dispositionDiagCodeMissing,
			"required durable producer disposition is missing for "+strconv.Itoa(diag.Missing)+" managed output revision(s); run `sandman dispositions backfill` or restore authoritative dispositions from backup; never delete job history to silence this")
	}
	if diag.Unreadable > 0 {
		add(dispositionDiagCodeUnreadable,
			strconv.Itoa(diag.Unreadable)+" producer disposition record(s) are unreadable/corrupt; inspect with `sandman check --deep` and restore sealed records from backup; readers stay fail-closed")
	}
	if diag.Unsupported > 0 {
		add(dispositionDiagCodeUnsupported,
			strconv.Itoa(diag.Unsupported)+" producer disposition record(s) use an unsupported schema/format; use a compatible binary or restore a matching backup; never downgrade or rewrite")
	}
	if diag.Conflict > 0 {
		add(dispositionDiagCodeConflict,
			strconv.Itoa(diag.Conflict)+" producer disposition conflict(s) (duplicate producers or job/document anchors); inspect with `sandman check --deep` and restore the correct sealed record from backup; never choose a more permissive value")
	}
	if diag.Mismatch > 0 || diag.LifecycleMismatch > 0 || diag.Dangling > 0 {
		n := diag.Mismatch + diag.LifecycleMismatch + diag.Dangling
		add(dispositionDiagCodeMismatch,
			strconv.Itoa(n)+" producer disposition mismatch/lifecycle/dangling finding(s); inspect with `sandman check --deep` and `sandman explain commit`, then restore authoritative evidence from backup; promotion stays fail-closed")
	}
	if diag.Unknown > 0 {
		add(dispositionDiagCodeUnknown,
			strconv.Itoa(diag.Unknown)+" managed output revision(s) have an explicit fail-closed unknown producer disposition; inspect with `sandman explain commit`/`sandman promote inspect`, restore producer evidence and rerun bounded `sandman dispositions backfill`, or keep the revision ineligible; do not delete job history")
	}
	return issues
}
