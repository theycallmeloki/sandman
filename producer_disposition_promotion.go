package main

// Promotion eligibility for durable producer dispositions. The scanner reads
// <state>/dispositions/<outputCommit>/*.json independently of job directories
// so deleting a producing job cannot turn a blocked managed revision into an
// eligible manual/external one. All reads are strict and fail closed: missing,
// unreadable, unsupported, conflicting, mismatched, or unknown dispositions
// are never treated as complete producer evidence.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/disposition"
	"sandman/internal/promotion"
	"sandman/internal/quality"
	"sandman/internal/store"
)

type promotionDispositionIssue struct {
	JobID    string
	FileName string
	Code     string
	Reason   string
}

type promotionDispositionScan struct {
	Present bool
	Valid   []*disposition.Record
	Issues  []promotionDispositionIssue
	Managed bool
}

func dispositionRecordJobID(rec *disposition.Record) string {
	if rec == nil {
		return ""
	}
	if rec.Producer.JobID != "" {
		return rec.Producer.JobID
	}
	if rec.Producer.Kind == disposition.ProducerManualCommit {
		return rec.OutputCommit
	}
	return ""
}

func dispositionJobIDFromFileName(name string) string {
	if name == "manual.json" {
		return ""
	}
	if strings.HasPrefix(name, "job-") && strings.HasSuffix(name, ".json") {
		id := strings.TrimSuffix(strings.TrimPrefix(name, "job-"), ".json")
		if storeValidJobID(id) {
			return id
		}
	}
	return ""
}

func classifyDispositionDecodeError(err error) (string, string) {
	if err == nil {
		return "", ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unsupported schemaVersion"),
		strings.Contains(msg, "unsupported format"):
		return "producer_disposition_schema_unsupported", msg
	case strings.Contains(msg, "does not match subject identity"),
		strings.Contains(msg, "recordHash mismatch"),
		strings.Contains(msg, "id ") && strings.Contains(msg, "does not match"):
		return "producer_disposition_mismatch", msg
	default:
		return "producer_disposition_unreadable", msg
	}
}

// scanPromotionDispositions enumerates and verifies all durable dispositions
// for one output commit. It never consults job records or job directories.
func (d *daemon) scanPromotionDispositions(repo, outputCommit string) promotionDispositionScan {
	var out promotionDispositionScan
	if d == nil || strings.TrimSpace(d.state) == "" || !storeValidJobID(outputCommit) {
		return out
	}
	dir := filepath.Join(d.dispositionsRoot(), outputCommit)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out
		}
		out.Present = true
		out.Managed = true
		out.Issues = append(out.Issues, promotionDispositionIssue{
			JobID:  outputCommit,
			Code:   "producer_disposition_unreadable",
			Reason: "producer disposition directory is unreadable: " + err.Error(),
		})
		return out
	}
	out.Present = len(entries) > 0
	type candidate struct {
		fileName string
		jobID    string
		data     []byte
	}
	var files []candidate
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(dir, name)
		info, lerr := os.Lstat(path)
		if lerr != nil {
			jobID := dispositionJobIDFromFileName(name)
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: "producer_disposition_unreadable",
				Reason: "producer disposition is unreadable: " + lerr.Error(),
			})
			if name != "manual.json" {
				out.Managed = true
			}
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			jobID := dispositionJobIDFromFileName(name)
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: "producer_disposition_unreadable",
				Reason: "producer disposition is not a regular file",
			})
			if name != "manual.json" {
				out.Managed = true
			}
			continue
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			jobID := dispositionJobIDFromFileName(name)
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: "producer_disposition_unreadable",
				Reason: "producer disposition is unreadable: " + rerr.Error(),
			})
			if name != "manual.json" {
				out.Managed = true
			}
			continue
		}
		files = append(files, candidate{fileName: name, jobID: dispositionJobIDFromFileName(name), data: b})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].fileName < files[j].fileName })

	for _, f := range files {
		name := f.fileName
		jobID := f.jobID
		var header struct {
			SchemaVersion int    `json:"schemaVersion"`
			Format        string `json:"format"`
			Repo          string `json:"repo"`
			OutputCommit  string `json:"outputCommit"`
			Ownership     string `json:"ownership"`
			Producer      struct {
				Kind  string `json:"kind"`
				JobID string `json:"jobId"`
			} `json:"producer"`
		}
		headerErr := json.Unmarshal(f.data, &header)
		if headerErr == nil {
			if header.Producer.JobID != "" {
				jobID = header.Producer.JobID
			}
			if header.Ownership == disposition.OwnershipManaged || header.Producer.Kind == disposition.ProducerJob || header.Producer.Kind == disposition.ProducerManualRun {
				out.Managed = true
			}
			if name != "manual.json" {
				out.Managed = true
			}
		}
		if headerErr != nil {
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: "producer_disposition_unreadable",
				Reason: "producer disposition is not valid JSON: " + headerErr.Error(),
			})
			if name != "manual.json" {
				out.Managed = true
			}
			continue
		}
		if header.SchemaVersion != 0 && header.SchemaVersion != disposition.SchemaVersion {
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: "producer_disposition_schema_unsupported",
				Reason: "producer disposition schemaVersion is unsupported",
			})
			continue
		}
		if header.Format != "" && header.Format != disposition.Format {
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: "producer_disposition_schema_unsupported",
				Reason: "producer disposition format is unsupported",
			})
			continue
		}
		if (header.Repo != "" && header.Repo != repo) || (header.OutputCommit != "" && header.OutputCommit != outputCommit) {
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: "producer_disposition_mismatch",
				Reason: "producer disposition subject does not match the source revision",
			})
			continue
		}
		rec, derr := disposition.Decode(f.data)
		if derr != nil {
			code, msg := classifyDispositionDecodeError(derr)
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: code, Reason: msg,
			})
			continue
		}
		if rec.Repo != repo || rec.OutputCommit != outputCommit || rec.FileName() != name {
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, FileName: name, Code: "producer_disposition_mismatch",
				Reason: "producer disposition subject or filename does not match the source revision",
			})
			continue
		}
		out.Valid = append(out.Valid, rec)
	}

	// Conflicting duplicate records for one producer are never resolved by
	// picking a more permissive one.
	byIdentity := map[string][]*disposition.Record{}
	byJob := map[string][]*disposition.Record{}
	for _, rec := range out.Valid {
		pid := disposition.ProducerID(rec.Producer.Kind, rec.Producer.JobID, rec.OutputCommit)
		identity := rec.Producer.Kind + "\x00" + pid
		byIdentity[identity] = append(byIdentity[identity], rec)
		if jobID := dispositionRecordJobID(rec); jobID != "" {
			byJob[jobID] = append(byJob[jobID], rec)
		}
	}
	conflictJobs := map[string]bool{}
	conflictFiles := map[string]bool{}
	for _, recs := range byIdentity {
		if len(recs) < 2 {
			continue
		}
		for _, rec := range recs {
			jobID := dispositionRecordJobID(rec)
			if jobID != "" {
				conflictJobs[jobID] = true
			}
			conflictFiles[rec.FileName()] = true
		}
	}
	for jobID, recs := range byJob {
		if len(recs) < 2 {
			continue
		}
		conflictJobs[jobID] = true
		for _, rec := range recs {
			conflictFiles[rec.FileName()] = true
		}
	}
	if len(conflictJobs) > 0 {
		sortedJobs := make([]string, 0, len(conflictJobs))
		for jobID := range conflictJobs {
			sortedJobs = append(sortedJobs, jobID)
		}
		sort.Strings(sortedJobs)
		for _, jobID := range sortedJobs {
			out.Issues = append(out.Issues, promotionDispositionIssue{
				JobID: jobID, Code: "producer_disposition_conflict",
				Reason: "conflicting duplicate producer dispositions exist for this output revision",
			})
		}
		filtered := out.Valid[:0]
		for _, rec := range out.Valid {
			if conflictFiles[rec.FileName()] || conflictJobs[dispositionRecordJobID(rec)] {
				continue
			}
			filtered = append(filtered, rec)
		}
		out.Valid = filtered
	}

	sort.Slice(out.Issues, func(i, j int) bool {
		a, b := out.Issues[i], out.Issues[j]
		if a.JobID != b.JobID {
			return a.JobID < b.JobID
		}
		if a.FileName != b.FileName {
			return a.FileName < b.FileName
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Reason < b.Reason
	})
	sort.Slice(out.Valid, func(i, j int) bool {
		ai, aj := dispositionRecordJobID(out.Valid[i]), dispositionRecordJobID(out.Valid[j])
		if ai != aj {
			return ai < aj
		}
		return out.Valid[i].FileName() < out.Valid[j].FileName()
	})
	return out
}

func (s promotionDispositionScan) validForJob(jobID string) []*disposition.Record {
	var out []*disposition.Record
	for _, rec := range s.Valid {
		if dispositionRecordJobID(rec) == jobID {
			out = append(out, rec)
		}
	}
	return out
}

func (s promotionDispositionScan) issuesForJob(jobID string) []promotionDispositionIssue {
	var out []promotionDispositionIssue
	for _, issue := range s.Issues {
		if issue.JobID == jobID || issue.JobID == "" {
			out = append(out, issue)
		}
	}
	return out
}

func promotionSourceManaged(rec *store.CommitRec, scan promotionDispositionScan) bool {
	if rec == nil {
		return false
	}
	if rec.ManagedJobID != "" || rec.ManagedPipeline != "" || rec.Lifecycle != "" {
		return true
	}
	return scan.Managed
}

func promotionCommitLifecycle(rec *store.CommitRec) string {
	if rec == nil {
		return disposition.LifecycleUnknown
	}
	if rec.Lifecycle != "" {
		return rec.Lifecycle
	}
	if rec.Finished {
		return disposition.LifecycleFinished
	}
	return disposition.LifecycleOpen
}

func dispositionLifecycleCompatible(disp, actual string) bool {
	if disp == actual {
		return true
	}
	// A discarded commit is cleanup acknowledgement of an abandoned managed
	// commit; the producer disposition remains the immutable abandonment.
	if disp == disposition.LifecycleAbandoned && actual == client.CommitLifecycleDiscarded {
		return true
	}
	return false
}

func dispositionQualityOutcome(state string) string {
	switch state {
	case disposition.QualityPassed:
		return quality.OutcomePassed
	case disposition.QualityFailed:
		return quality.OutcomeFailed
	case disposition.QualityAbsentPolicy:
		return quality.OutcomeAbsentPolicy
	case disposition.QualityWrongRevision:
		return quality.OutcomeWrongRevision
	case disposition.QualityMismatchedHash:
		return quality.OutcomeMismatchedHash
	default:
		return quality.OutcomeUnavailable
	}
}

func dispositionQualityContract(rec *disposition.Record) *client.PromotionQualityContract {
	if rec == nil {
		return nil
	}
	c := &client.PromotionQualityContract{
		SchemaVersion:        1,
		Required:             rec.Quality.Required,
		Outcome:              rec.Quality.ContractOutcome,
		JobID:                rec.Producer.JobID,
		Pipeline:             rec.Producer.Pipeline,
		PipelineVersion:      rec.Producer.PipelineVersion,
		SpecCommit:           rec.Producer.SpecCommit,
		OutputCommit:         rec.OutputCommit,
		ExecutionPlanHash:    rec.Producer.ExecutionPlanHash,
		ExecutionIdentityKey: rec.Producer.ExecutionIdentityKey,
	}
	if rec.Quality.PolicyHash != nil {
		c.PolicyHash = *rec.Quality.PolicyHash
	}
	if rec.Quality.ReportHash != nil {
		c.ReportHash = *rec.Quality.ReportHash
	}
	if c.Outcome == "" {
		c.Outcome = rec.Quality.EvidenceState
	}
	if c.Outcome == quality.OutcomeAbsentPolicy {
		c.Required = false
	}
	return c
}

// dispositionSynthesizedProducer builds a fail-closed production entry from a
// durable disposition when the producing job record no longer exists. All
// surviving evidence gaps (manifest, job record) remain visible and blocking.
func (d *daemon) dispositionSynthesizedProducer(rec *disposition.Record, sourceCommit string) client.PromotionProducerJob {
	jobID := dispositionRecordJobID(rec)
	if jobID == "" {
		jobID = sourceCommit
	}
	datums := client.PromotionDatumCounts{
		Total:     rec.Execution.Datums.Total,
		Processed: rec.Execution.Datums.Processed,
		Recovered: rec.Execution.Datums.Recovered,
		Failed:    rec.Execution.Datums.Failed,
		Skipped:   rec.Execution.Datums.Skipped,
	}
	state := rec.Execution.State
	if state == "" || state == disposition.StateUnknown || state == disposition.StateMissing {
		if rec.Completeness == disposition.CompletenessUnknown {
			state = stateValueMissing
		}
	}
	partial := rec.Execution.Datums.PartialOutput || rec.Completeness == disposition.CompletenessPartial
	qstate := dispositionQualityOutcome(rec.Quality.EvidenceState)
	pj := client.PromotionProducerJob{
		JobID:                   jobID,
		Pipeline:                rec.Producer.Pipeline,
		PipelineVersion:         rec.Producer.PipelineVersion,
		SpecCommit:              rec.Producer.SpecCommit,
		ExecutionPlanHash:       rec.Producer.ExecutionPlanHash,
		ExecutionIdentityKey:    rec.Producer.ExecutionIdentityKey,
		ManifestID:              "",
		ManifestAvailable:       false,
		State:                   state,
		OutputCommit:            sourceCommit,
		InputBindings:           []client.PromotionInputBinding{},
		InputCommits:            append([]string{}, rec.Inputs.InputCommits...),
		Finished:                rec.Timestamps.FinishedAt,
		Datums:                  datums,
		PartialOutput:           partial,
		Eligible:                false,
		BlockingReasons:         []string{},
		QualityState:            qstate,
		QualityContract:         dispositionQualityContract(rec),
		DispositionID:           rec.ID,
		DispositionHash:         rec.RecordHash,
		DispositionSource:       rec.Source,
		DispositionCompleteness: rec.Completeness,
		DispositionOwnership:    rec.Ownership,
		ProducerRecordAvailable: false,
	}
	for _, b := range rec.Inputs.Bindings {
		p := append([]int{}, b.Path...)
		if p == nil {
			p = []int{}
		}
		pj.InputBindings = append(pj.InputBindings, client.PromotionInputBinding{
			Path: p, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
		})
	}
	if pj.InputCommits == nil {
		pj.InputCommits = []string{}
	}
	if rep, err := quality.LoadProtectedReport(d.state, jobID); err == nil && rep.Contract != nil && rep.Contract.OutputCommit == sourceCommit {
		if pj.QualityContract == nil {
			pj.QualityContract = promotionQualityContract(rep.Contract)
		}
	}
	return pj
}

const stateValueMissing = "missing"

func dispositionIssueProducer(issue promotionDispositionIssue, sourceCommit string) client.PromotionProducerJob {
	jobID := issue.JobID
	if jobID == "" {
		jobID = sourceCommit
	}
	return client.PromotionProducerJob{
		JobID:                   jobID,
		Pipeline:                "",
		ManifestID:              "",
		ManifestAvailable:       false,
		State:                   stateValueMissing,
		OutputCommit:            sourceCommit,
		InputBindings:           []client.PromotionInputBinding{},
		InputCommits:            []string{},
		Eligible:                false,
		BlockingReasons:         []string{},
		DispositionID:           "",
		DispositionHash:         "",
		DispositionSource:       "missing",
		DispositionCompleteness: disposition.CompletenessUnknown,
		DispositionOwnership:    disposition.OwnershipManaged,
		ProducerRecordAvailable: false,
	}
}

func dispositionReasonCodes(rec *disposition.Record) []string {
	if rec == nil {
		return nil
	}
	out := make([]string, 0, len(rec.BlockingReasons)+1)
	out = append(out, rec.BlockingReasons...)
	if rec.Completeness != disposition.CompletenessComplete && rec.Reason.Code != "" {
		out = append(out, rec.Reason.Code)
	}
	return out
}

func addDispositionReasons(rec *disposition.Record, add func(string)) {
	for _, r := range dispositionReasonCodes(rec) {
		r = strings.TrimSpace(r)
		if r == "" || len(r) > 128 {
			continue
		}
		add(r)
	}
}

// evaluateProducerDisposition combines durable disposition evidence with the
// surviving commit/job/assessment evidence for one producer. It never returns
// an eligible result for a managed producer whose disposition is missing,
// unreadable, unsupported, conflicting, mismatched, unknown, failed, partial,
// or abandoned.
func (d *daemon) evaluateProducerDisposition(sourceRec *store.CommitRec, scan promotionDispositionScan, pj *client.PromotionProducerJob, jobRec *jobRec, assessmentRec *assessment.Assessment) (blocked bool, status string, reasons []string, detail string) {
	if pj == nil || sourceRec == nil {
		return false, "", nil, ""
	}
	jobID := pj.JobID
	var addList []string
	add := func(code string) {
		if code == "" {
			return
		}
		for _, existing := range addList {
			if existing == code {
				return
			}
		}
		addList = append(addList, code)
	}
	issues := scan.issuesForJob(jobID)
	recs := scan.validForJob(jobID)
	if len(issues) > 0 {
		for _, issue := range issues {
			add(issue.Code)
			if issue.Reason != "" {
				detail = joinNonEmpty(detail, "; ", issue.Code+": "+issue.Reason)
			}
		}
		status = promotion.OutcomeUnavailable
		sort.Strings(addList)
		return true, status, addList, detail
	}
	if len(recs) > 1 {
		add("producer_disposition_conflict")
		return true, promotion.OutcomeUnavailable, addList, "multiple durable producer dispositions exist for this producer"
	}
	if len(recs) == 0 {
		add("producer_disposition_missing")
		if !pj.ProducerRecordAvailable {
			add("producer_state_missing")
			add("producer_record_deleted")
		}
		return true, promotion.OutcomeUnavailable, addList, "required durable producer disposition is missing for managed output revision"
	}
	rec := recs[0]
	if rec.OutputCommit != sourceRec.ID || rec.Repo != sourceRec.Repo {
		add("producer_disposition_mismatch")
		detail = joinNonEmpty(detail, "; ", "producer disposition subject does not match the source revision")
	}
	if dispositionRecordJobID(rec) != jobID {
		add("producer_disposition_mismatch")
		detail = joinNonEmpty(detail, "; ", "producer disposition job identity does not match the producer")
	}
	if rec.Ownership != disposition.OwnershipManaged {
		add("producer_disposition_mismatch")
		detail = joinNonEmpty(detail, "; ", "producer disposition ownership is not managed for a managed output revision")
	}
	if !pj.ProducerRecordAvailable {
		add("producer_record_deleted")
	}
	if pj.OutputCommit != "" && pj.OutputCommit != rec.OutputCommit {
		add("producer_disposition_mismatch")
		detail = joinNonEmpty(detail, "; ", "producer disposition output commit does not match the producer job")
	}
	if pj.Pipeline != "" && rec.Producer.Pipeline != "" && pj.Pipeline != rec.Producer.Pipeline {
		add("producer_disposition_mismatch")
		detail = joinNonEmpty(detail, "; ", "producer disposition pipeline does not match the producer job")
	}
	if pj.PipelineVersion != 0 && rec.Producer.PipelineVersion != 0 && pj.PipelineVersion != rec.Producer.PipelineVersion {
		add("producer_disposition_mismatch")
		detail = joinNonEmpty(detail, "; ", "producer disposition pipeline version does not match the producer job")
	}
	// Commit identity digest, when recorded, must still bind the commit record.
	if rec.Digests.Commit != nil && *rec.Digests.Commit != "" {
		if current := dispositionCommitDigestValue(sourceRec); current != "" && current != *rec.Digests.Commit {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition commit digest does not match the durable commit record")
		}
	}
	// Job anchors and terminal state must agree with the disposition when the
	// job record survives.
	if jobRec != nil {
		if jobRec.DispositionID != "" && jobRec.DispositionID != rec.ID {
			add("producer_disposition_conflict")
			detail = joinNonEmpty(detail, "; ", "job dispositionId anchor does not match the durable disposition record")
		}
		if jobRec.DispositionHash != "" && jobRec.DispositionHash != rec.RecordHash {
			add("producer_disposition_conflict")
			detail = joinNonEmpty(detail, "; ", "job dispositionHash anchor does not match the durable disposition record")
		}
		if jobRec.State != "" && rec.Execution.State != "" && jobRec.State != rec.Execution.State {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition execution state does not match the durable job record")
		}
	}
	if assessmentRec != nil {
		if assessmentRec.Subject.JobID != "" && assessmentRec.Subject.JobID != jobID {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition and revision assessment job identities differ")
		}
		if assessmentRec.Subject.OutputCommit != "" && assessmentRec.Subject.OutputCommit != rec.OutputCommit {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition and revision assessment output commits differ")
		}
		if assessmentRec.Execution.State != "" && rec.Execution.State != "" &&
			assessmentRec.Execution.State != rec.Execution.State {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition execution state does not match the revision assessment")
		}
		if assessmentRec.Execution.Outcome != "" && rec.Execution.Outcome != "" {
			wantOutcome := assessment.OutcomeSuccess
			switch rec.Execution.State {
			case disposition.StateFailure:
				if rec.Execution.Datums.PartialOutput || rec.Completeness == disposition.CompletenessPartial {
					wantOutcome = assessment.OutcomePartial
				} else {
					wantOutcome = assessment.OutcomeFailure
				}
			case disposition.StateKilled, disposition.StateSkipped:
				wantOutcome = assessment.OutcomeFailure
			}
			if assessmentRec.Execution.Outcome != wantOutcome {
				add("producer_disposition_mismatch")
				detail = joinNonEmpty(detail, "; ", "producer disposition execution outcome does not match the revision assessment")
			}
		}
	}
	// Commit lifecycle cross-check. A disposition may never claim a published
	// finished revision when the durable commit is abandoned/retained/open, or
	// vice versa.
	actualLifecycle := promotionCommitLifecycle(sourceRec)
	dispLifecycle := rec.Publication.OutputCommitLifecycle
	if !dispositionLifecycleCompatible(dispLifecycle, actualLifecycle) {
		add("producer_disposition_mismatch")
		detail = joinNonEmpty(detail, "; ", "producer disposition publication lifecycle does not match the managed output commit")
	}
	if rec.Publication.Outcome == disposition.PubPublished {
		if dispLifecycle != disposition.LifecycleFinished || actualLifecycle != disposition.LifecycleFinished {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition claims a published revision whose output commit is not finished")
		}
	} else if rec.Publication.Outcome == disposition.PubRetained {
		if dispLifecycle != disposition.LifecycleRetained {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition retention does not match its lifecycle")
		}
	} else if rec.Publication.Outcome == disposition.PubSuppressed || rec.Publication.Outcome == disposition.PubQuarantined {
		if dispLifecycle != disposition.LifecycleAbandoned {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition non-publication does not match its lifecycle")
		}
	} else {
		add("producer_disposition_mismatch")
		detail = joinNonEmpty(detail, "; ", "producer disposition publication outcome is unknown")
	}
	if actualLifecycle != disposition.LifecycleFinished {
		if head, err := d.store.BranchHead(sourceRec.Repo, sourceRec.Branch); err == nil && head == sourceRec.ID {
			add("producer_disposition_mismatch")
			detail = joinNonEmpty(detail, "; ", "producer disposition is non-publishing but the managed output commit advanced the branch")
		}
	}

	negative := false
	failedStatus := false
	addNegative := func(code string) {
		add(code)
		negative = true
		failedStatus = true
	}
	addBlocking := func() {
		addDispositionReasons(rec, add)
	}
	switch rec.Completeness {
	case disposition.CompletenessComplete:
		if rec.Execution.State != disposition.StateSuccess {
			add("producer_disposition_mismatch")
			switch rec.Execution.State {
			case disposition.StateFailure:
				addNegative("producer_failed")
			case disposition.StateKilled:
				addNegative("producer_killed")
			case disposition.StateSkipped:
				addNegative("producer_skipped")
			default:
				add("producer_state_" + rec.Execution.State)
			}
		}
		if rec.Execution.Outcome != "success" {
			add("producer_disposition_mismatch")
		}
		if rec.Execution.Datums.PartialOutput {
			add("producer_disposition_mismatch")
			addNegative("partial_output")
			addNegative("producer_failed")
		}
		if rec.Publication.Outcome != disposition.PubPublished || dispLifecycle != disposition.LifecycleFinished {
			addNegative("not_published")
		}
		switch rec.Quality.EvidenceState {
		case disposition.QualityPassed, disposition.QualityAbsentPolicy:
		case disposition.QualityFailed:
			add("producer_disposition_mismatch")
			addNegative("quality_rejected")
		case disposition.QualityUnavailable:
			add("quality_evidence_unavailable")
		case disposition.QualityWrongRevision:
			add("quality_evidence_wrong_revision")
		case disposition.QualityMismatchedHash:
			add("quality_evidence_mismatched_hash")
		default:
			add("producer_disposition_unknown")
			add("quality_evidence_unavailable")
		}
	case disposition.CompletenessPartial:
		addNegative("partial_output")
		addNegative("producer_failed")
		addBlocking()
		if rec.Publication.Outcome != disposition.PubPublished && rec.Publication.Outcome != disposition.PubRetained &&
			rec.Publication.Outcome != disposition.PubQuarantined {
			addNegative("not_published")
		}
	case disposition.CompletenessFailed:
		addBlocking()
		if rec.Execution.Datums.PartialOutput {
			addNegative("partial_output")
			addNegative("producer_failed")
		}
		if len(rec.BlockingReasons) == 0 && rec.Reason.Code == "" {
			addNegative("producer_failed")
		}
		if rec.Publication.Outcome != disposition.PubPublished && rec.Publication.Outcome != disposition.PubRetained {
			add("not_published")
		}
		if rec.Quality.EvidenceState == disposition.QualityFailed {
			add("quality_rejected")
		}
		// Completeness failed means the producer is ineligible even if its
		// blockingReasons only carry a quality/disposition code.
		negative = true
		failedStatus = true
	case disposition.CompletenessAbandoned:
		addBlocking()
		if rec.Execution.State == disposition.StateKilled {
			add("producer_killed")
		}
		if rec.Reason.Code == "producer_cancelled" || rec.Execution.State == disposition.StateKilled {
			if rec.Reason.Code == "producer_cancelled" {
				add("producer_cancelled")
			}
		}
		if rec.Publication.Outcome != disposition.PubPublished {
			add("not_published")
		}
		negative = true
		failedStatus = true
	case disposition.CompletenessUnknown:
		add("producer_disposition_unknown")
		addBlocking()
		if rec.Execution.State != "" && rec.Execution.State != disposition.StateSuccess && rec.Execution.State != disposition.StateUnknown && rec.Execution.State != disposition.StateMissing {
			switch rec.Execution.State {
			case disposition.StateFailure:
				add("producer_failed")
			case disposition.StateKilled:
				add("producer_killed")
			case disposition.StateSkipped:
				add("producer_skipped")
			}
		}
		if !pj.ProducerRecordAvailable {
			add("producer_record_deleted")
		}
	default:
		add("producer_disposition_unknown")
	}
	if negative {
		// Preserve explicit state failure codes even for failed completeness.
		switch rec.Execution.State {
		case disposition.StateFailure:
			add("producer_failed")
		case disposition.StateKilled:
			add("producer_killed")
		case disposition.StateSkipped:
			add("producer_skipped")
		}
	}
	if failedStatus || negative {
		status = promotion.OutcomeFailed
	} else if status == "" {
		status = promotion.OutcomeUnavailable
	} else {
		status = promotion.OutcomeUnavailable
	}
	if len(addList) == 0 {
		return false, "", nil, ""
	}
	sort.Strings(addList)
	if detail == "" {
		detail = "producer disposition blocks promotion: " + strings.Join(addList, ", ")
	}
	return true, status, addList, detail
}

func joinNonEmpty(a, sep, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + sep + b
}

// dispositionJobRecord loads the durable job record only when the caller did
// not already have it; a missing/corrupt record is reported as unavailable.
func dispositionJobRecord(d *daemon, jobID string) (*jobRec, bool) {
	if d == nil || jobID == "" {
		return nil, false
	}
	rec, err := d.loadJobRec(jobID)
	if err != nil {
		return nil, false
	}
	if rec.OutputCommit == "" {
		return rec, true
	}
	return rec, true
}
