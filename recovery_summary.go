package main

// Read-only failed-job recovery summary derivation and daemon evidence
// gathering. The summary projects existing durable job, outcome, quality,
// commit, assessment, disposition, manifest, and log-availability evidence;
// it never writes state, executes actions, or reinterprets promotion rules.

import (
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"sandman/client"
)

const (
	recoveryMaxReasonBytes     = 1024
	recoveryMaxMessageBytes    = 1024
	recoveryMaxQuarantineBytes = 512
)

// recoveryEvidence is the bounded evidence input to the pure summary
// derivation. A nil commit means the output commit record is absent or
// unreadable and must fail closed as unknown lifecycle/output state.
type recoveryEvidence struct {
	rec            *jobRec
	assessment     *client.AssessmentSummary
	disposition    *client.DispositionSummary
	commit         *client.Commit
	multiProducer  bool
	commitBlockers []string
	logsAvailable  bool
}

func recoverySummaryEligible(state string) bool {
	return state == stateFailure || state == stateKilled
}

// (d *daemon) recoverySummaryForJobRec gathers bounded evidence for one
// terminal failed/killed job and derives the additive recovery summary.
// It returns nil only when the job is not a terminal failure/kill.
func (d *daemon) recoverySummaryForJobRec(rec *jobRec, assessment *client.AssessmentSummary, disposition *client.DispositionSummary) *client.RecoverySummary {
	if rec == nil || !recoverySummaryEligible(rec.State) {
		return nil
	}
	ev := recoveryEvidence{
		rec:         rec,
		assessment:  assessment,
		disposition: disposition,
	}
	if rec.OutputCommit != "" && d != nil && d.store != nil {
		if cmRec, err := d.store.LoadCommitByID(rec.OutputCommit); err == nil && cmRec != nil {
			cm := cmRec.Commit()
			ev.commit = &cm
			scan := d.scanPromotionDispositions(cm.Repo, rec.OutputCommit)
			jobIDs := map[string]bool{}
			for _, r := range scan.Valid {
				if id := dispositionRecordJobID(r); id != "" {
					jobIDs[id] = true
				}
			}
			if len(scan.Valid) > 1 || len(jobIDs) > 1 || (len(jobIDs) == 1 && !jobIDs[rec.ID]) {
				ev.multiProducer = true
			}
			// Commit-level scanner issues attributable to another producer
			// or to the whole revision keep the projection fail-closed.
			jobIssues := len(scan.issuesForJob(rec.ID))
			if len(scan.Issues) > jobIssues {
				ev.multiProducer = true
				for _, issue := range scan.Issues {
					if issue.JobID == rec.ID {
						continue
					}
					ev.commitBlockers = append(ev.commitBlockers, issue.Code)
				}
			}
			if len(scan.Valid) > 1 {
				if agg := dispositionSummaryAggregate(scan.Valid); agg != nil {
					ev.commitBlockers = append(ev.commitBlockers, agg.BlockingReasons...)
				}
			}
		}
	}
	if d != nil {
		ev.logsAvailable = d.recoveryLogsAvailable(rec.ID)
	}
	return buildRecoverySummary(ev)
}

// recoveryLogsAvailable reports retained, readable, non-empty job log
// evidence. It never reads log content into the summary.
func (d *daemon) recoveryLogsAvailable(jobID string) bool {
	if d == nil || !storeValidJobID(jobID) {
		return false
	}
	f, err := os.Open(d.logPath(jobID))
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode().IsRegular() && fi.Size() > 0
}

func recoveryUniqueDatumCount(rec *jobRec) int {
	ids := map[string]bool{}
	for _, id := range rec.DatumIDs {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range rec.DatumStates {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range rec.DatumResults {
		if id != "" {
			ids[id] = true
		}
	}
	return len(ids)
}

func recoveryCounts(rec *jobRec) client.RecoveryCounts {
	pc := promotionDatumCounts(rec)
	processed, recovered, failed, skipped := pc.Processed, pc.Recovered, pc.Failed, pc.Skipped
	if processed < 0 {
		processed = 0
	}
	if recovered < 0 {
		recovered = 0
	}
	if failed < 0 {
		failed = 0
	}
	if skipped < 0 {
		skipped = 0
	}
	terminal := processed + recovered + failed + skipped
	total := recoveryUniqueDatumCount(rec)
	if total < terminal {
		total = terminal
	}
	remaining := total - terminal
	if remaining < 0 {
		remaining = 0
	}
	return client.RecoveryCounts{
		Total:     total,
		Processed: processed,
		Recovered: recovered,
		Failed:    failed,
		Skipped:   skipped,
		Remaining: remaining,
	}
}

// recoveryJobOutcome clones the record and refreshes the independent
// outcome dimensions on the clone only; the persisted record is never
// mutated. Legacy records without a durable outcome derive the existing
// compatibility view.
func recoveryJobOutcome(rec *jobRec) *client.JobOutcome {
	if rec == nil {
		return nil
	}
	cp := *rec
	finalizeJobOutcome(&cp)
	return cloneJobOutcome(cp.Outcome)
}

func recoveryBounded(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func recoveryBoundWithEllipsis(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func recoveryCommitLifecycle(cm *client.Commit) string {
	if cm == nil {
		return "unknown"
	}
	switch cm.Lifecycle {
	case client.CommitLifecycleOpen, client.CommitLifecycleFinished,
		client.CommitLifecycleAbandoned, client.CommitLifecycleRetained,
		client.CommitLifecycleDiscarded:
		return cm.Lifecycle
	case "":
		if cm.Finished {
			return client.CommitLifecycleFinished
		}
		return client.CommitLifecycleOpen
	default:
		return "unknown"
	}
}

func recoveryPublicationValue(pub string) string {
	switch pub {
	case client.PublicationOutcomePublished, client.PublicationOutcomeQuarantined,
		client.PublicationOutcomeRetained, client.PublicationOutcomeSuppressed:
		return pub
	case "":
		return "unknown"
	default:
		return "unknown"
	}
}

func recoveryOutputSummary(rec *jobRec, outcome *client.JobOutcome, commit *client.Commit, partial bool, counts client.RecoveryCounts, qualityRejected bool, category string) client.RecoveryOutput {
	out := client.RecoveryOutput{Partial: partial}
	if rec.OutputCommit == "" {
		out.State = client.RecoveryOutputNone
		return out
	}
	out.Commit = rec.OutputCommit
	branch := ""
	if commit != nil {
		branch = commit.Branch
	}
	if branch == "" {
		branch = rec.ReplayBranch
	}
	if branch == "" {
		branch = rec.BackfillDestinationBranch
	}
	out.Branch = branch

	lifecycle := recoveryCommitLifecycle(commit)
	out.Lifecycle = lifecycle
	empty := commit != nil && commit.Empty
	out.Empty = empty
	publication := "unknown"
	reason := ""
	// A legacy record whose commit evidence is unavailable has no durable
	// publication observation; an explicit outcome remains authoritative.
	if outcome != nil && (commit != nil || rec.Outcome != nil) {
		publication = recoveryPublicationValue(outcome.Publication)
		reason = recoveryBoundWithEllipsis(outcome.PublicationReason, recoveryMaxQuarantineBytes)
	}
	out.Publication = publication
	out.Reason = reason

	switch {
	case rec.State == stateKilled:
		out.State = client.RecoveryOutputAbandoned
	case qualityRejected:
		out.State = client.RecoveryOutputAbandoned
	case lifecycle == client.CommitLifecycleAbandoned || lifecycle == client.CommitLifecycleDiscarded ||
		publication == client.PublicationOutcomeSuppressed || publication == client.PublicationOutcomeQuarantined:
		out.State = client.RecoveryOutputAbandoned
	case commit == nil || lifecycle == client.CommitLifecycleOpen || lifecycle == "unknown" || publication == "unknown":
		out.State = client.RecoveryOutputUnknown
	case empty:
		out.State = client.RecoveryOutputAbandoned
	case category == client.RecoveryCategoryDaemonRestart || category == client.RecoveryCategoryUpstreamFailure:
		// Restart and propagated-failure records never prove a usable
		// complete revision from partial crash evidence.
		out.State = client.RecoveryOutputUnknown
	case partial &&
		(lifecycle == client.CommitLifecycleFinished || lifecycle == client.CommitLifecycleRetained) &&
		(publication == client.PublicationOutcomePublished || publication == client.PublicationOutcomeRetained):
		out.State = client.RecoveryOutputPartial
	case counts.Failed == 0 && !partial &&
		(lifecycle == client.CommitLifecycleFinished || lifecycle == client.CommitLifecycleRetained) &&
		(publication == client.PublicationOutcomePublished || publication == client.PublicationOutcomeRetained):
		out.State = client.RecoveryOutputComplete
	default:
		out.State = client.RecoveryOutputUnknown
	}
	return out
}

func recoveryTimeoutEvidence(rec *jobRec) bool {
	if rec == nil {
		return false
	}
	if rec.TimedOut || rec.Timeout != nil {
		return true
	}
	reason := strings.TrimSpace(rec.Reason)
	if strings.HasPrefix(reason, "job_timeout:") || strings.HasPrefix(reason, "phase_timeout:") {
		return true
	}
	return rec.State == stateKilled && (reason == "job deadline exceeded" || strings.Contains(reason, "deadline exceeded"))
}

func recoveryDatumFailureReason(reason string) bool {
	if strings.HasPrefix(reason, "datum ") && strings.Contains(reason, " failed") {
		return true
	}
	if i := strings.Index(reason, "; datum "); i >= 0 && strings.Contains(reason[i:], " failed") {
		return true
	}
	return false
}

func recoveryQualityGateFailed(rec *jobRec, assessment *client.AssessmentSummary) bool {
	if assessment != nil && assessment.Classification == "quality_rejected" {
		return true
	}
	if rec != nil && rec.Quality != nil {
		switch rec.Quality.State {
		case client.QualityStateFailed, client.QualityStateQuarantined, client.QualityStateQuarantineFailed:
			return true
		}
	}
	return false
}

func recoveryQualityRejected(rec *jobRec, assessment *client.AssessmentSummary) bool {
	if recoveryQualityGateFailed(rec, assessment) {
		return true
	}
	if rec != nil && rec.Quality != nil && rec.Quality.State == client.QualityStateUnavailable {
		return true
	}
	reason := ""
	if rec != nil {
		reason = strings.TrimSpace(rec.Reason)
	}
	for _, prefix := range []string{"quality gate failed", "quality evaluation", "quality report persistence failed"} {
		if strings.HasPrefix(reason, prefix) {
			return true
		}
	}
	return false
}

func recoveryPublicationFailure(reason string) bool {
	r := strings.ToLower(strings.TrimSpace(reason))
	if r == "" {
		return false
	}
	for _, prefix := range []string{
		"publish:", "publish ", "publication", "upload output", "upload ",
		"egress:", "egress ", "merge output", "output repository", "start output commit",
		"finish output", "finish commit", "tombstone ", "statistics commit", "post-publication",
	} {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	for _, marker := range []string{
		"stale-head", "stale head", "retarget", "publication failed", "upload failed", "statistics",
	} {
		if strings.Contains(r, marker) {
			return true
		}
	}
	return false
}

func recoveryInputEnvironmentFailure(reason string) bool {
	r := strings.ToLower(strings.TrimSpace(reason))
	if r == "" {
		return false
	}
	for _, marker := range []string{
		"materialize input", "materialize view", "execution request:", "input binding",
		"input bindings", "input commit", "input declaration", "input preparation",
		"missing input", "no view source", "unsupported input binding", "legacy input commit",
		"context requirement not satisfied", "context preflight", "context pack",
		"quota_exceeded", "quota ", "disk_pressure", "disk pressure",
		"no execution host", "unplaceable", "placement ",
		"customization:", "secret", "invalid secret name", "environment", "provision",
	} {
		if strings.Contains(r, marker) {
			return true
		}
	}
	return false
}

func recoveryInternalFailure(reason string) bool {
	r := strings.ToLower(strings.TrimSpace(reason))
	if r == "" {
		return false
	}
	for _, marker := range []string{
		"internal error", "panic", "execution plan", "plan mismatch", "policy mismatch",
		"side-effect policy", "persist ", "persistence failure", "failed to persist",
		"invariant", "contradiction", "coding error", "assertion", "storage failure",
		"save job", "load job", "state write",
	} {
		if strings.Contains(r, marker) {
			return true
		}
	}
	return false
}

func recoveryFailureCategory(rec *jobRec, counts client.RecoveryCounts, assessment *client.AssessmentSummary) (category, source string) {
	if rec == nil {
		return client.RecoveryCategoryUnknown, client.RecoveryCategorySourceUnknown
	}
	reason := strings.TrimSpace(rec.Reason)
	if recoveryTimeoutEvidence(rec) {
		return client.RecoveryCategoryTimeout, client.RecoveryCategorySourceDerived
	}
	if rec.State == stateKilled {
		return client.RecoveryCategoryCancelled, client.RecoveryCategorySourceDerived
	}
	if strings.HasPrefix(reason, "upstream job ") && strings.Contains(reason, " failed") {
		return client.RecoveryCategoryUpstreamFailure, client.RecoveryCategorySourceDerived
	}
	if reason == "daemon restarted mid-job" {
		return client.RecoveryCategoryDaemonRestart, client.RecoveryCategorySourceDerived
	}
	if strings.Contains(reason, "execution host:") {
		return client.RecoveryCategoryWorkerLost, client.RecoveryCategorySourceDerived
	}
	if counts.Failed > 0 || recoveryDatumFailureReason(reason) {
		return client.RecoveryCategoryDatumFailure, client.RecoveryCategorySourceDerived
	}
	if recoveryQualityRejected(rec, assessment) {
		return client.RecoveryCategoryQualityRejected, client.RecoveryCategorySourceDerived
	}
	if recoveryPublicationFailure(reason) {
		return client.RecoveryCategoryPublication, client.RecoveryCategorySourceDerived
	}
	if recoveryInputEnvironmentFailure(reason) {
		return client.RecoveryCategoryInputEnvironment, client.RecoveryCategorySourceDerived
	}
	if recoveryInternalFailure(reason) {
		return client.RecoveryCategoryInternal, client.RecoveryCategorySourceDerived
	}
	return client.RecoveryCategoryUnknown, client.RecoveryCategorySourceUnknown
}

func recoveryDefaultReasonMessage(code string) string {
	switch code {
	case "producer_failed":
		return "producer execution failed"
	case "producer_killed":
		return "producer execution was killed"
	case "producer_cancelled":
		return "producer execution was cancelled"
	case "producer_skipped":
		return "producer execution was skipped"
	case "partial_output":
		return "partial output revision"
	case "quality_rejected":
		return "quality gate failed"
	case "not_published":
		return "output revision was not published"
	case "output_commit_unfinished":
		return "output commit is not finished and published"
	case "output_commit_unpublished":
		return "output commit is absent from the output repository"
	case "no_output_commit":
		return "terminal success produced no output revision"
	case "zero_datum_empty":
		return "zero-datum execution produced no output revision"
	case "timeout":
		return "producer execution exceeded its deadline"
	case "manifest_missing":
		return "producing job reproducibility manifest is unavailable"
	case "quality_evidence_unavailable":
		return "required quality evidence is unavailable"
	case "producer_disposition_missing":
		return "required durable producer disposition is missing for managed output revision"
	case "producer_disposition_unreadable":
		return "producer disposition is unreadable"
	case "producer_disposition_conflict":
		return "conflicting producer dispositions exist for this output revision"
	case "producer_disposition_mismatch":
		return "producer disposition subject does not match the output revision"
	case "assessment_unavailable":
		return "revision assessment is unavailable"
	default:
		return ""
	}
}

func recoveryDefinitiveReason(code string) bool {
	switch code {
	case "producer_failed", "producer_killed", "producer_cancelled", "producer_skipped",
		"quality_rejected", "partial_output", "not_published",
		"output_commit_unfinished", "output_commit_unpublished",
		"no_output_commit", "zero_datum_empty", "timeout":
		return true
	}
	return false
}

func recoveryDispositionAllows(disp *client.DispositionSummary) bool {
	if disp == nil {
		return false
	}
	if disp.Required {
		return disp.Origin == client.DispositionOriginPersisted &&
			disp.Available && disp.Completeness == client.DispositionCompletenessComplete
	}
	switch disp.Ownership {
	case client.DispositionOwnershipManual:
		return disp.Origin == client.DispositionOriginManual ||
			(disp.Origin == client.DispositionOriginPersisted && disp.Completeness == client.DispositionCompletenessComplete)
	default:
		return disp.Origin == client.DispositionOriginPersisted && disp.Completeness == client.DispositionCompletenessComplete
	}
}

func recoveryPromotionSummary(rec *jobRec, ev recoveryEvidence, counts client.RecoveryCounts, output client.RecoveryOutput, partial bool, outcome *client.JobOutcome, timeout bool) client.RecoveryPromotion {
	out := client.RecoveryPromotion{
		Status:               client.RecoveryPromotionUnknown,
		Policy:               "require",
		DestinationEvaluated: false,
		Reasons:              []client.RecoveryReason{},
		Warnings:             []client.RecoveryWarning{},
	}
	if ev.assessment != nil {
		out.Classification = ev.assessment.Classification
		out.ProductionEligible = ev.assessment.ProductionEligible
		for _, w := range ev.assessment.Warnings {
			if w.Code == "" {
				continue
			}
			out.Warnings = append(out.Warnings, client.RecoveryWarning{
				Code:    w.Code,
				Message: recoveryBoundWithEllipsis(w.Message, recoveryMaxMessageBytes),
			})
		}
	}
	if out.Classification == "" {
		out.Classification = "unverified"
	}
	out.Warnings = recoverySortedWarnings(out.Warnings)

	reasonMessages := map[string]string{}
	addReason := func(code, message string) {
		code = strings.TrimSpace(code)
		if code == "" {
			return
		}
		message = recoveryBoundWithEllipsis(message, recoveryMaxMessageBytes)
		if existing, ok := reasonMessages[code]; ok {
			if existing == "" && message != "" {
				reasonMessages[code] = message
			}
			return
		}
		reasonMessages[code] = message
	}
	if ev.assessment != nil {
		for _, r := range ev.assessment.Reasons {
			if !r.Blocking {
				continue
			}
			addReason(r.Code, r.Message)
		}
	}
	if ev.disposition != nil {
		for _, code := range ev.disposition.BlockingReasons {
			msg := ""
			if ev.disposition.Reason.Code == code {
				msg = ev.disposition.Reason.Message
			}
			if msg == "" {
				msg = recoveryDefaultReasonMessage(code)
			}
			addReason(code, msg)
		}
	}
	for _, code := range ev.commitBlockers {
		msg := recoveryDefaultReasonMessage(code)
		addReason(code, msg)
	}

	// Synthesized state-derived blockers keep the projection fail-closed
	// when assessment or disposition evidence is missing or unreadable.
	jobReason := ""
	if rec != nil {
		jobReason = recoveryBoundWithEllipsis(rec.Reason, recoveryMaxMessageBytes)
	}
	switch {
	case rec != nil && rec.State == stateFailure:
		msg := jobReason
		if msg == "" {
			msg = recoveryDefaultReasonMessage("producer_failed")
		}
		addReason("producer_failed", msg)
	case rec != nil && rec.State == stateKilled:
		msg := jobReason
		if msg == "" {
			msg = recoveryDefaultReasonMessage("producer_killed")
		}
		addReason("producer_killed", msg)
		if timeout {
			addReason("timeout", recoveryDefaultReasonMessage("timeout"))
		} else {
			addReason("producer_cancelled", recoveryDefaultReasonMessage("producer_cancelled"))
		}
	}
	if recoveryQualityGateFailed(rec, ev.assessment) {
		msg := recoveryDefaultReasonMessage("quality_rejected")
		if rec != nil && rec.Quality != nil && strings.TrimSpace(rec.Quality.Reason) != "" {
			msg = rec.Quality.Reason
		}
		addReason("quality_rejected", msg)
	}
	if partial {
		addReason("partial_output", recoveryDefaultReasonMessage("partial_output"))
	}
	if rec != nil && rec.OutputCommit != "" && output.State != client.RecoveryOutputNone {
		publishedOK := output.Publication == client.PublicationOutcomePublished &&
			output.Lifecycle == client.CommitLifecycleFinished
		if !publishedOK {
			addReason("not_published", recoveryDefaultReasonMessage("not_published"))
		}
	}

	codes := make([]string, 0, len(reasonMessages))
	for code := range reasonMessages {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, code := range codes {
		out.Reasons = append(out.Reasons, client.RecoveryReason{
			Code:     code,
			Blocking: true,
			Message:  reasonMessages[code],
		})
	}

	if output.State == client.RecoveryOutputNone {
		out.Status = client.RecoveryPromotionNotApplicable
		return out
	}

	definitive := false
	for _, code := range codes {
		if recoveryDefinitiveReason(code) {
			definitive = true
			break
		}
	}
	if ev.disposition != nil {
		switch ev.disposition.Completeness {
		case client.DispositionCompletenessPartial, client.DispositionCompletenessFailed,
			client.DispositionCompletenessAbandoned:
			definitive = true
		}
	}
	if ev.assessment != nil {
		switch ev.assessment.Classification {
		case "quality_rejected", "execution_failed", "not_published", "no_output":
			definitive = true
		}
	}
	switch {
	case definitive:
		out.Status = client.RecoveryPromotionBlocked
	case ev.multiProducer:
		out.Status = client.RecoveryPromotionUnknown
	case ev.assessment != nil && ev.assessment.Available &&
		ev.assessment.Classification == "production_ready" && ev.assessment.ProductionEligible &&
		len(out.Reasons) == 0 && output.State == client.RecoveryOutputComplete &&
		recoveryDispositionAllows(ev.disposition):
		out.Status = client.RecoveryPromotionAllowed
	default:
		out.Status = client.RecoveryPromotionUnknown
	}
	return out
}

func recoverySortedWarnings(in []client.RecoveryWarning) []client.RecoveryWarning {
	if len(in) == 0 {
		return []client.RecoveryWarning{}
	}
	seen := map[string]bool{}
	out := make([]client.RecoveryWarning, 0, len(in))
	for _, w := range in {
		key := w.Code + "\x00" + w.Message
		if w.Code == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

func recoveryQuarantineEvidence(q *client.QualityQuarantineEvidence) *client.RecoveryQuarantine {
	if q == nil {
		return nil
	}
	out := &client.RecoveryQuarantine{
		Repository: q.Repository,
		Branch:     q.Branch,
		PathPrefix: q.PathPrefix,
		Commit:     q.Commit,
		Error:      recoveryBoundWithEllipsis(q.Error, recoveryMaxQuarantineBytes),
	}
	if !q.Attempted && out.Repository == "" && out.Branch == "" && out.PathPrefix == "" && out.Commit == "" && out.Error == "" {
		return nil
	}
	return out
}

func recoveryQuarantine(outcome *client.JobOutcome, rec *jobRec) *client.RecoveryQuarantine {
	if outcome != nil {
		if q := recoveryQuarantineEvidence(outcome.Quarantine); q != nil {
			return q
		}
	}
	if rec != nil && rec.Quality != nil {
		return recoveryQuarantineEvidence(rec.Quality.Quarantine)
	}
	return nil
}

func recoveryPreservedSummary(rec *jobRec, counts client.RecoveryCounts, output client.RecoveryOutput, outcome *client.JobOutcome, logsAvailable bool) client.RecoveryPreserved {
	preserved := client.RecoveryPreserved{
		SuccessfulDatums: counts.Processed + counts.Recovered,
		LogsAvailable:    logsAvailable,
	}
	if rec == nil {
		return preserved
	}
	preserved.DatumResults = len(rec.DatumResults) > 0 ||
		(rec.Manifest != nil && len(rec.Manifest.DatumResults) > 0) ||
		len(rec.DatumIDs) > 0 || len(rec.DatumStates) > 0
	if rec.OutputCommit != "" {
		preserved.OutputCommit = rec.OutputCommit
		preserved.OutputLifecycle = output.Lifecycle
	}
	preserved.Quarantine = recoveryQuarantine(outcome, rec)
	if rec.Manifest != nil && rec.Manifest.ID != "" {
		preserved.ManifestID = rec.Manifest.ID
	}
	return preserved
}

// recoveryRetrySafetyNote is the fixed bounded caveat attached to the
// failed-only replay suggestion. It names the deterministic preflight
// conditions that can still refuse replay instead of implying retry always
// succeeds or retries this job in place.
const recoveryRetrySafetyNote = "replay preflight may refuse with unreplayable items if recorded inputs, pipeline version, image digest, carried outputs, or the recorded remote worker are unavailable"

// recoverySafeCommandIdentifier reports whether s can appear unquoted in a
// copyable shell command hint: short, printable-ASCII, and free of shell
// metacharacters. Identifiers outside this set are shell-quoted by
// recoveryCommandIdentifier when they are still valid identifier values.
func recoverySafeCommandIdentifier(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '-', c == ':', c == '@', c == '+':
		default:
			return false
		}
	}
	return true
}

// recoveryValidCommandIdentifier applies the store safe-name boundary plus
// printable/bounded constraints. Path separators, leading dots, control
// characters, and over-long values are never embedded (even quoted) in a
// command hint; the action is omitted instead.
func recoveryValidCommandIdentifier(s string) bool {
	if s == "" || len(s) > 256 || s == "." || s == ".." || s[0] == '.' {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c == '/' || c == '\\' || c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// recoveryShellQuote quotes s for POSIX shells using single quotes, escaping
// embedded single quotes as '\”. Safe identifiers are returned unchanged.
func recoveryShellQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for i := range len(s) {
		if s[i] == '\'' {
			b.WriteString(`'\''`)
			continue
		}
		b.WriteByte(s[i])
	}
	b.WriteByte('\'')
	return b.String()
}

// recoveryCommandIdentifier returns the shell-safe command token for s and
// whether s may be addressed at all.
func recoveryCommandIdentifier(s string) (string, bool) {
	if !recoveryValidCommandIdentifier(s) {
		return "", false
	}
	if recoverySafeCommandIdentifier(s) {
		return s, true
	}
	return recoveryShellQuote(s), true
}

// recoveryRecordedFailedDatum reports whether at least one datum is durably
// recorded failed. Failed-only replay selects datums from DatumStates, so
// legacy counter-only records (no recorded failed datum) cannot be retried
// in place by that command and must not present a replay suggestion as if
// they could.
func recoveryRecordedFailedDatum(rec *jobRec) bool {
	if rec == nil {
		return false
	}
	for id, state := range rec.DatumStates {
		if id == "" {
			continue
		}
		if state == stateFailure || state == stateFailed {
			return true
		}
	}
	return false
}

// recoveryRetryActionAllowed encodes the deterministic safety conditions for
// offering failed-only replay: a positive failed count, at least one
// replay-selectable failed datum, and a failure category that is not a
// propagated upstream failure (which never executed locally).
func recoveryRetryActionAllowed(rec *jobRec, category string, counts client.RecoveryCounts) bool {
	if rec == nil || counts.Failed <= 0 {
		return false
	}
	if category == client.RecoveryCategoryUpstreamFailure {
		return false
	}
	return recoveryRecordedFailedDatum(rec)
}

func recoverySuggestedActions(rec *jobRec, category string, counts client.RecoveryCounts, output client.RecoveryOutput, preserved client.RecoveryPreserved) []client.RecoveryAction {
	actions := []client.RecoveryAction{}
	jobID, jobOK := "", false
	if rec != nil {
		jobID, jobOK = recoveryCommandIdentifier(rec.ID)
	}
	if jobOK {
		actions = append(actions, client.RecoveryAction{
			Kind:    client.RecoveryActionInspectInputs,
			Label:   "Inspect inputs and job evidence",
			Command: "sandman explain job " + jobID,
		})
	}
	if jobOK && preserved.LogsAvailable {
		actions = append(actions, client.RecoveryAction{
			Kind:    client.RecoveryActionInspectLogs,
			Label:   "Inspect logs",
			Command: "sandman logs " + jobID,
		})
	}
	if jobOK && counts.Failed > 0 {
		actions = append(actions, client.RecoveryAction{
			Kind:    client.RecoveryActionInspectFailedDatums,
			Label:   "Inspect failed datums",
			Command: "sandman datum list " + jobID,
		})
	}
	if output.Partial && output.Commit != "" {
		if commitID, ok := recoveryCommandIdentifier(output.Commit); ok {
			actions = append(actions, client.RecoveryAction{
				Kind:    client.RecoveryActionInspectPartialOutput,
				Label:   "Inspect partial output",
				Command: "sandman explain commit " + commitID,
			})
		}
	}
	if jobOK && recoveryRetryActionAllowed(rec, category, counts) {
		actions = append(actions, client.RecoveryAction{
			Kind:       client.RecoveryActionRetryFailed,
			Label:      "Retry failed datums with a failed-only replay",
			Command:    "sandman job replay " + jobID + " --failed-only",
			SafetyNote: recoveryRetrySafetyNote,
		})
	}
	return actions
}

// buildRecoverySummary is the pure, deterministic projection of recovery
// evidence. Identical durable evidence yields identical output; arrays are
// always non-nil; no wall clock, randomness, or map iteration order leaks.
func buildRecoverySummary(ev recoveryEvidence) *client.RecoverySummary {
	if ev.rec == nil || !recoverySummaryEligible(ev.rec.State) {
		return nil
	}
	rec := ev.rec
	counts := recoveryCounts(rec)
	partial := promotionProducerPartialOutput(rec)
	outcome := recoveryJobOutcome(rec)
	category, categorySource := recoveryFailureCategory(rec, counts, ev.assessment)
	qualityRejected := recoveryQualityRejected(rec, ev.assessment)
	output := recoveryOutputSummary(rec, outcome, ev.commit, partial, counts, qualityRejected, category)
	timeout := recoveryTimeoutEvidence(rec)
	promotion := recoveryPromotionSummary(rec, ev, counts, output, partial, outcome, timeout)
	preserved := recoveryPreservedSummary(rec, counts, output, outcome, ev.logsAvailable)
	out := &client.RecoverySummary{
		SchemaVersion:   client.RecoverySummarySchemaVersion,
		JobID:           rec.ID,
		Pipeline:        rec.Pipeline,
		PipelineVersion: rec.Version,
		State:           rec.State,
		Failure: client.RecoveryFailure{
			Category:       category,
			Reason:         recoveryBoundWithEllipsis(rec.Reason, recoveryMaxReasonBytes),
			CategorySource: categorySource,
		},
		Counts:           counts,
		Output:           output,
		Promotion:        promotion,
		Preserved:        preserved,
		SuggestedActions: recoverySuggestedActions(rec, category, counts, output, preserved),
	}
	return out
}
