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
	qstate := quality.NormalizeEvidenceState(rec.Quality.EvidenceState)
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
			pj.QualityContract = quality.ToPromotionContract(rep.Contract)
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

// producerDispositionGateInput adapts durable scan/job/assessment evidence
// into the structured input of the authoritative pure promotion disposition
// gate. The gate and its integration into producer eligibility live in
// internal/promotion; this adapter only resolves daemon I/O. An empty input
// (never a fail-open complete record) is returned when evidence cannot be
// scoped to a source commit and producer.
func (d *daemon) producerDispositionGateInput(sourceRec *store.CommitRec, scan promotionDispositionScan, pj *client.PromotionProducerJob, jobRec *jobRec, assessmentRec *assessment.Assessment) promotion.DispositionGateInput {
	if pj == nil || sourceRec == nil {
		return promotion.DispositionGateInput{}
	}
	jobID := pj.JobID
	issues := scan.issuesForJob(jobID)
	gateIssues := make([]promotion.DispositionGateIssue, 0, len(issues))
	for _, issue := range issues {
		gateIssues = append(gateIssues, promotion.DispositionGateIssue{Code: issue.Code, Reason: issue.Reason})
	}
	actualLifecycle := promotionCommitLifecycle(sourceRec)
	in := promotion.DispositionGateInput{
		JobID:                   jobID,
		ProducerOutputCommit:    pj.OutputCommit,
		ProducerPipeline:        pj.Pipeline,
		ProducerPipelineVersion: pj.PipelineVersion,
		ProducerRecordAvailable: pj.ProducerRecordAvailable,
		SourceRepo:              sourceRec.Repo,
		SourceCommit:            sourceRec.ID,
		Issues:                  gateIssues,
		Records:                 scan.validForJob(jobID),
		CommitLifecycle:         actualLifecycle,
		CurrentCommitDigest:     dispositionCommitDigestValue(sourceRec),
	}
	if actualLifecycle != disposition.LifecycleFinished {
		if head, err := d.store.BranchHead(sourceRec.Repo, sourceRec.Branch); err == nil && head == sourceRec.ID {
			in.BranchHeadMatchesSource = true
		}
	}
	if jobRec != nil {
		in.Job = &promotion.DispositionGateJob{
			Present:         true,
			State:           jobRec.State,
			DispositionID:   jobRec.DispositionID,
			DispositionHash: jobRec.DispositionHash,
		}
	}
	if assessmentRec != nil {
		in.Assessment = &promotion.DispositionGateAssessment{
			Present:             true,
			SubjectJobID:        assessmentRec.Subject.JobID,
			SubjectOutputCommit: assessmentRec.Subject.OutputCommit,
			ExecutionState:      assessmentRec.Execution.State,
			ExecutionOutcome:    assessmentRec.Execution.Outcome,
		}
	}
	return in
}
