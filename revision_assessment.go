package main

// Persistence and daemon integration for immutable revision assessments.
//
// An assessment is written once per terminal producing job under
// <state>/assessments/<jobId>.json before the terminal job record that names
// it becomes visible. The document is deterministic from durable job,
// quality, manifest, execution-plan, pipeline-version, commit, artifact, and
// policy evidence; it reads no wall clock and contains no secret values.
// Writes are atomic and write-once: identical bytes/hashes are idempotent and
// differing bytes for the same id are an integrity conflict that is never
// overwritten.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/project"
	"sandman/internal/quality"
	"sandman/internal/stateinventory"
)

// errAssessmentConflict reports differing assessment bytes for an existing
// deterministic id. The existing record is authoritative and never rewritten.
var errAssessmentConflict = errors.New("revision assessment integrity conflict")

func assessmentDigestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func assessmentDigestJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return assessmentDigestBytes(b)
}

func assessmentOptString(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func assessmentBounded(s string, max int) string {
	s = strings.TrimSpace(s)
	if max > 0 && len(s) > max {
		s = s[:max]
	}
	return s
}

func (d *daemon) assessmentsRoot() string {
	return filepath.Join(d.state, stateinventory.RootAssessments)
}

// assessmentPath returns the immutable record path for jobID. Invalid job
// identities (path separators, traversal, empty) are refused.
func (d *daemon) assessmentPath(jobID string) string {
	if !storeValidJobID(jobID) {
		return ""
	}
	return filepath.Join(d.assessmentsRoot(), jobID+".json")
}

// loadRevisionAssessment reads and strictly verifies one persisted record.
func (d *daemon) loadRevisionAssessment(jobID string) (*assessment.Assessment, []byte, error) {
	path := d.assessmentPath(jobID)
	if path == "" {
		return nil, nil, fmt.Errorf("revision assessment: invalid job id %q", jobID)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	a, err := assessment.Decode(b)
	if err != nil {
		return nil, nil, fmt.Errorf("revision assessment %s: %w", jobID, err)
	}
	if a.Subject.JobID != jobID {
		return nil, nil, fmt.Errorf("revision assessment %s: subject jobId %q mismatch", jobID, a.Subject.JobID)
	}
	return a, b, nil
}

// saveRevisionAssessment persists one immutable assessment with write-once
// semantics. Existing identical hashes are an idempotent success; existing
// differing bytes/hashes are an integrity conflict and never overwritten.
func (d *daemon) saveRevisionAssessment(a *assessment.Assessment) ([]byte, error) {
	if a == nil {
		return nil, fmt.Errorf("revision assessment: nil document")
	}
	if err := a.Seal(); err != nil {
		return nil, err
	}
	if err := assessment.Validate(a); err != nil {
		return nil, err
	}
	path := d.assessmentPath(a.Subject.JobID)
	if path == "" {
		return nil, fmt.Errorf("revision assessment: invalid job id %q", a.Subject.JobID)
	}
	b, err := assessment.CanonicalJSON(*a)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if existing, existingBytes, rerr := d.loadRevisionAssessment(a.Subject.JobID); rerr == nil {
		if existing.AssessmentHash == a.AssessmentHash && existing.ID == a.ID {
			return existingBytes, nil
		}
		return nil, fmt.Errorf("%w: job %s already has assessment %s (%s), refusing %s (%s)",
			errAssessmentConflict, a.Subject.JobID, existing.ID, existing.AssessmentHash, a.ID, a.AssessmentHash)
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: existing assessment for job %s is unreadable: %v", errAssessmentConflict, a.Subject.JobID, rerr)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("revision assessment: create directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return nil, fmt.Errorf("revision assessment: create temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("revision assessment: chmod temp: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("revision assessment: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("revision assessment: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("revision assessment: close temp: %w", err)
	}
	// Link is atomic and refuses an existing target, so a concurrent writer
	// can never overwrite a committed record.
	if err := os.Link(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		if existing, existingBytes, rerr := d.loadRevisionAssessment(a.Subject.JobID); rerr == nil {
			if existing.AssessmentHash == a.AssessmentHash && existing.ID == a.ID {
				return existingBytes, nil
			}
			return nil, fmt.Errorf("%w: job %s assessment write conflicted with existing record", errAssessmentConflict, a.Subject.JobID)
		}
		return nil, fmt.Errorf("revision assessment: commit %s: %w", a.Subject.JobID, err)
	}
	_ = os.Remove(tmpName)
	if df, derr := os.Open(dir); derr == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return b, nil
}

// ensureRevisionAssessment links an existing immutable assessment or builds
// and persists the first one for a terminal job. It is called before the
// terminal job record is written; a persistence failure is returned so the
// caller fails closed.
func (d *daemon) ensureRevisionAssessment(rec *jobRec) error {
	if rec == nil || !terminalJobState(rec.State) || rec.assessmentDeferred {
		return nil
	}
	if d == nil || strings.TrimSpace(d.state) == "" {
		return nil
	}
	path := d.assessmentPath(rec.ID)
	if path == "" {
		return fmt.Errorf("revision assessment: invalid job id %q", rec.ID)
	}
	if existing, _, err := d.loadRevisionAssessment(rec.ID); err == nil {
		if rec.Pipeline != "" && existing.Subject.Repo != rec.Pipeline {
			return fmt.Errorf("%w: assessment %s subject repo %q does not match job pipeline %q",
				errAssessmentConflict, rec.ID, existing.Subject.Repo, rec.Pipeline)
		}
		if rec.AssessmentID != "" && rec.AssessmentID != existing.ID {
			return fmt.Errorf("%w: job %s assessmentId %q disagrees with record %q",
				errAssessmentConflict, rec.ID, rec.AssessmentID, existing.ID)
		}
		if rec.AssessmentHash != "" && rec.AssessmentHash != existing.AssessmentHash {
			return fmt.Errorf("%w: job %s assessmentHash %q disagrees with record %q",
				errAssessmentConflict, rec.ID, rec.AssessmentHash, existing.AssessmentHash)
		}
		rec.AssessmentID = existing.ID
		rec.AssessmentHash = existing.AssessmentHash
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("revision assessment for job %s is unreadable: %w", rec.ID, err)
	}
	if rec.AssessmentID != "" || rec.AssessmentHash != "" {
		return fmt.Errorf("revision assessment %s referenced by job %s is missing", rec.AssessmentID, rec.ID)
	}
	a, err := d.buildRevisionAssessment(rec)
	if err != nil {
		return err
	}
	a.Normalize()
	if err := a.Seal(); err != nil {
		return err
	}
	if _, err := d.saveRevisionAssessment(&a); err != nil {
		return err
	}
	rec.AssessmentID = a.ID
	rec.AssessmentHash = a.AssessmentHash
	return nil
}

type assessmentQualityResult struct {
	quality assessment.Quality
	gaps    []assessment.Gap
}

func assessmentGap(code, source, message string) assessment.Gap {
	return assessment.Gap{Code: code, Source: source, Message: assessmentBounded(message, 512)}
}

func assessmentContractSnapshot(c *quality.Contract) *assessment.ContractSnapshot {
	if c == nil {
		return nil
	}
	schema := c.SchemaVersion
	if schema == 0 {
		schema = quality.ContractSchemaVersion
	}
	return &assessment.ContractSnapshot{
		SchemaVersion:        schema,
		Required:             c.Required,
		PolicyHash:           c.PolicyHash,
		ReportHash:           c.ReportHash,
		Outcome:              c.Outcome,
		JobID:                c.JobID,
		Pipeline:             c.Pipeline,
		PipelineVersion:      c.PipelineVersion,
		SpecCommit:           c.SpecCommit,
		OutputCommit:         c.OutputCommit,
		ExecutionPlanHash:    c.ExecutionPlanHash,
		ExecutionIdentityKey: c.ExecutionIdentityKey,
	}
}

func assessmentQuarantinePolicy(q *project.Quality) *assessment.QuarantinePolicy {
	if q == nil || q.Quarantine == nil {
		return nil
	}
	enabled := true
	if q.Quarantine.Enabled != nil {
		enabled = *q.Quarantine.Enabled
	}
	onFailure := q.Quarantine.OnFailure
	if onFailure == "" {
		onFailure = project.QualityOnFailureQuarantine
	}
	return &assessment.QuarantinePolicy{
		Enabled:    enabled,
		OnFailure:  onFailure,
		Repository: q.Quarantine.Repository,
		Branch:     q.Quarantine.Branch,
		PathPrefix: q.Quarantine.PathPrefix,
	}
}

func assessmentQuarantineEvidence(q *client.QualityQuarantineEvidence) *assessment.QuarantineEvidence {
	if q == nil {
		return nil
	}
	return &assessment.QuarantineEvidence{
		Enabled:    q.Enabled,
		Policy:     q.Policy,
		Attempted:  q.Attempted,
		Repository: q.Repository,
		Branch:     q.Branch,
		PathPrefix: q.PathPrefix,
		Commit:     q.Commit,
		Error:      assessmentBounded(q.Error, 512),
		Historical: q.Historical,
	}
}

// buildAssessmentQuality verifies durable quality evidence against the
// producer job, archived pipeline declaration, expected contract, report,
// and protected mirror. Verified pass/fail is complete evidence; missing,
// wrong-revision, or hash-mismatched required evidence is an explicit gap.
func (d *daemon) buildAssessmentQuality(rec *jobRec, q *project.Quality) assessmentQualityResult {
	res := assessmentQualityResult{
		quality: assessment.Quality{
			EvidenceState: assessment.QualityAbsentPolicy,
			FailedChecks:  []string{},
			PolicyHash:    nil,
			ReportHash:    nil,
			Contract:      nil,
			State:         nil,
			Passed:        nil,
			Quarantined:   nil,
		},
	}
	summary := rec.Quality
	contract := rec.QualityContract
	declared := q != nil || contract != nil || summary != nil
	if !declared {
		return res
	}
	res.quality.Declared = true
	required := false
	if contract != nil && contract.Required {
		required = true
	}
	if q != nil || summary != nil {
		required = true
	}
	res.quality.Required = required
	res.quality.Contract = assessmentContractSnapshot(contract)

	var policyHash string
	if contract != nil {
		policyHash = contract.PolicyHash
	}
	if policyHash == "" && q != nil {
		if h, err := quality.PolicyHash(q); err == nil {
			policyHash = h
		}
	}
	if policyHash != "" {
		res.quality.PolicyHash = assessmentOptString(policyHash)
	}
	if summary != nil {
		if summary.Reason != "" {
			res.quality.Reason = assessmentBounded(summary.Reason, 512)
		}
		if summary.State != "" {
			res.quality.State = assessmentOptString(summary.State)
		} else {
			res.quality.State = assessmentOptString(quality.OutcomePassed)
		}
		res.quality.FailedChecks = append([]string{}, summary.FailedChecks...)
	}

	rep, rerr := quality.LoadReport(d.jobDir(rec.ID))
	if rerr != nil {
		if errors.Is(rerr, os.ErrNotExist) {
			if required || summary != nil || contract != nil {
				res.quality.EvidenceState = assessment.QualityUnavailable
				res.quality.State = assessmentOptString(client.QualityStateUnavailable)
				res.quality.ReportAvailable = false
				res.gaps = append(res.gaps, assessmentGap(
					assessment.ReasonQualityEvidenceUnavailable, "quality",
					"required quality evidence is unavailable: quality report is missing"))
			}
			return res
		}
		res.quality.EvidenceState = assessment.QualityUnavailable
		res.quality.State = assessmentOptString(client.QualityStateUnavailable)
		res.quality.ReportAvailable = false
		res.gaps = append(res.gaps, assessmentGap(
			assessment.ReasonQualityEvidenceUnavailable, "quality",
			"required quality evidence is unreadable: "+rerr.Error()))
		return res
	}
	res.quality.ReportAvailable = true

	actualReportHash, hashErr := quality.ReportHash(rep)
	if hashErr == nil {
		res.quality.ReportHash = assessmentOptString(actualReportHash)
	}
	repContract := rep.Contract
	wrongRev := []string{}
	mismatch := []string{}
	if hashErr != nil {
		mismatch = append(mismatch, "quality report cannot be hashed: "+hashErr.Error())
	}
	if rep.JobID != "" && rep.JobID != rec.ID {
		wrongRev = append(wrongRev, "quality report job id does not match the producer job")
	}
	if rep.Pipeline != "" && rec.Pipeline != "" && rep.Pipeline != rec.Pipeline {
		wrongRev = append(wrongRev, "quality report pipeline does not match the producer job")
	}
	if rep.OutputCommit != "" && rep.OutputCommit != rec.OutputCommit {
		wrongRev = append(wrongRev, "quality report output commit does not match the source revision")
	}
	checkIdentity := func(c *quality.Contract, source string) {
		if c == nil {
			return
		}
		if c.JobID != "" && c.JobID != rec.ID {
			wrongRev = append(wrongRev, source+" job id does not match the producer job")
		}
		if c.Pipeline != "" && rec.Pipeline != "" && c.Pipeline != rec.Pipeline {
			wrongRev = append(wrongRev, source+" pipeline does not match the producer job")
		}
		if c.OutputCommit != "" && rec.OutputCommit != "" && c.OutputCommit != rec.OutputCommit {
			wrongRev = append(wrongRev, source+" output commit does not match the producer job output")
		}
		if c.OutputCommit != "" && rec.OutputCommit == "" {
			wrongRev = append(wrongRev, source+" output commit is present for a job with no output commit")
		}
		if c.PipelineVersion != 0 && rec.Version != 0 && c.PipelineVersion != rec.Version {
			wrongRev = append(wrongRev, source+" pipeline version does not match the producer job")
		}
		if c.SpecCommit != "" && rec.SpecCommit != "" && c.SpecCommit != rec.SpecCommit {
			wrongRev = append(wrongRev, source+" spec commit does not match the producer job")
		}
		planHash := rec.ExecutionPlanHash
		if planHash == "" && rec.ExecutionPlan != nil {
			planHash = rec.ExecutionPlan.IdentityHash()
		}
		if c.ExecutionPlanHash != "" && planHash != "" && c.ExecutionPlanHash != planHash {
			wrongRev = append(wrongRev, source+" execution plan hash does not match the producer job")
		}
		execID := ""
		if rec.ExecutionIdentity != nil {
			execID = rec.ExecutionIdentity.Key()
		}
		if c.ExecutionIdentityKey != "" && execID != "" && c.ExecutionIdentityKey != execID {
			wrongRev = append(wrongRev, source+" execution identity does not match the producer job")
		}
	}
	checkIdentity(contract, "job quality contract")
	checkIdentity(repContract, "quality report contract")

	if repContract != nil {
		if err := quality.VerifyReportContract(rep); err != nil {
			mismatch = append(mismatch, err.Error())
		}
		if repContract.ReportHash != "" && repContract.ReportHash != actualReportHash {
			mismatch = append(mismatch, "quality report hash mismatch")
		}
		if repContract.SchemaVersion > quality.ContractSchemaVersion {
			mismatch = append(mismatch, "quality report contract schemaVersion is unsupported")
		}
	}
	if contract != nil {
		if contract.SchemaVersion > quality.ContractSchemaVersion {
			mismatch = append(mismatch, "job quality contract schemaVersion is unsupported")
		}
		if contract.ReportHash != "" && contract.ReportHash != actualReportHash {
			mismatch = append(mismatch, "job quality contract report hash mismatch")
		}
		if contract.Required && contract.ReportHash == "" {
			mismatch = append(mismatch, "job quality contract is missing its expected report hash")
		}
		if repContract == nil && contract.Required {
			mismatch = append(mismatch, "quality report is missing its contract binding")
		}
		if contract.PolicyHash != "" {
			if repContract != nil && repContract.PolicyHash != "" && repContract.PolicyHash != contract.PolicyHash {
				mismatch = append(mismatch, "quality policy hash mismatch between job contract and report contract")
			}
			if q != nil {
				if actualPolicy, herr := quality.PolicyHash(q); herr == nil && actualPolicy != contract.PolicyHash {
					mismatch = append(mismatch, "quality policy hash does not match the recorded pipeline quality declaration")
				}
			}
		}
	}
	if repContract != nil && contract == nil {
		mismatch = append(mismatch, "job record is missing the expected quality contract")
	}
	if len(mismatch) == 0 {
		reportOutcome := quality.OutcomePassed
		if !rep.Passed {
			reportOutcome = quality.OutcomeFailed
		}
		if contract != nil && contract.Outcome != "" && contract.Outcome != reportOutcome {
			mismatch = append(mismatch, "quality contract outcome does not match the report")
		}
		if summary != nil && summary.State != "" {
			summaryPassed := summary.State == client.QualityStatePassed
			summaryFailed := summary.State == client.QualityStateFailed ||
				summary.State == client.QualityStateQuarantined ||
				summary.State == client.QualityStateQuarantineFailed
			if (summaryPassed && !rep.Passed) || (summaryFailed && rep.Passed) {
				mismatch = append(mismatch, "quality report outcome does not match the persisted job quality summary")
			}
		}
	}
	if len(mismatch) == 0 && d != nil && d.state != "" {
		mirror, merr := quality.LoadProtectedReport(d.state, rec.ID)
		if merr == nil {
			res.quality.ProtectedMirrorAvailable = true
			if mh, herr := quality.ReportHash(mirror); herr != nil || mh != actualReportHash {
				mismatch = append(mismatch, "protected quality evidence mirror does not match the primary quality report")
			}
		} else if !errors.Is(merr, os.ErrNotExist) {
			mismatch = append(mismatch, "protected quality evidence mirror is unreadable")
		}
	}

	switch {
	case len(wrongRev) > 0:
		res.quality.EvidenceState = assessment.QualityWrongRevision
		res.quality.State = assessmentOptString(client.QualityStateUnavailable)
		res.gaps = append(res.gaps, assessmentGap(
			assessment.ReasonQualityWrongRevision, "quality",
			"quality evidence belongs to a different revision or execution identity: "+strings.Join(wrongRev, "; ")))
	case len(mismatch) > 0:
		res.quality.EvidenceState = assessment.QualityMismatchedHash
		res.quality.State = assessmentOptString(client.QualityStateUnavailable)
		res.gaps = append(res.gaps, assessmentGap(
			assessment.ReasonQualityMismatchedHash, "quality",
			"quality evidence integrity mismatch: "+strings.Join(mismatch, "; ")))
	default:
		if rep.Passed {
			res.quality.EvidenceState = assessment.QualityPassed
		} else {
			res.quality.EvidenceState = assessment.QualityFailed
		}
		res.quality.Passed = new(rep.Passed)
		res.quality.Quarantined = new(rep.Quarantined || (summary != nil && summary.Quarantined))
		if res.quality.State == nil {
			if rep.Passed {
				res.quality.State = assessmentOptString(client.QualityStatePassed)
			} else {
				res.quality.State = assessmentOptString(client.QualityStateFailed)
			}
		}
		names := []string{}
		if len(rep.Checks) > 0 {
			for _, fc := range rep.FailedChecks() {
				name := fc.Name
				if name == "" {
					name = "quality"
				}
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			names = append(names, res.quality.FailedChecks...)
		}
		if len(names) == 0 && rep.Passed == false {
			names = append(names, "quality")
		}
		res.quality.FailedChecks = assessmentUniqueSortedStrings(names)
	}
	return res
}

func assessmentUniqueSortedStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func sortedUniqueCommits(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, c := range in {
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func assessmentDatumCounts(rec *jobRec) (total, processed, recovered, failed, skipped int) {
	processed, recovered, failed, skipped = rec.Processed, rec.Recovered, rec.Failed, rec.Skipped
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
	total = len(ids)
	if total == 0 {
		total = processed + recovered + failed + skipped
	}
	if processed+recovered+failed+skipped == 0 && total > 0 {
		for id := range ids {
			outcome := rec.DatumStates[id]
			if outcome == "" {
				outcome = rec.DatumResults[id].Outcome
			}
			switch outcome {
			case stateSuccess:
				processed++
			case stateRecovered:
				recovered++
			case stateFailure, stateFailed:
				failed++
			case stateSkipped:
				skipped++
			}
		}
	}
	return
}

// buildRevisionAssessment derives the deterministic assessment document from
// durable job evidence. It never reads a wall clock and never mutates the
// job record.
func (d *daemon) buildRevisionAssessment(rec *jobRec) (assessment.Assessment, error) {
	if rec == nil {
		return assessment.Assessment{}, fmt.Errorf("revision assessment: nil job record")
	}
	finalizeJobOutcome(rec)
	var gaps []assessment.Gap
	addGap := func(code, source, message string) {
		gaps = append(gaps, assessmentGap(code, source, message))
	}
	var digests assessment.Digests

	// Pipeline version archive evidence.
	var pl pipelineRec
	var pipelineVersionDigest *string
	if rec.Version <= 0 || rec.Pipeline == "" {
		addGap(assessment.ReasonPipelineVersionUnavailable, "pipelineVersion", "recorded pipeline version is unavailable")
	} else {
		path := d.versionPath(rec.Pipeline, rec.Version)
		if raw, err := os.ReadFile(path); err != nil {
			addGap(assessment.ReasonPipelineVersionUnavailable, "pipelineVersion",
				fmt.Sprintf("archived pipeline version %d for %q is unavailable", rec.Version, rec.Pipeline))
		} else {
			var loaded pipelineRec
			if err := json.Unmarshal(raw, &loaded); err != nil {
				addGap(assessment.ReasonPipelineVersionUnavailable, "pipelineVersion",
					fmt.Sprintf("archived pipeline version %d for %q is unreadable: %v", rec.Version, rec.Pipeline, err))
			} else {
				if loaded.Version == 0 {
					loaded.Version = rec.Version
				}
				if loaded.Pipeline.Name != "" && loaded.Pipeline.Name != rec.Pipeline {
					addGap(assessment.ReasonSubjectMismatch, "pipelineVersion", "archived pipeline name does not match the producer job")
				}
				if loaded.Version != rec.Version {
					addGap(assessment.ReasonSubjectMismatch, "pipelineVersion", "archived pipeline version does not match the producer job")
				}
				pl = loaded
				dig := assessmentDigestBytes(raw)
				pipelineVersionDigest = &dig
			}
		}
	}
	digests.PipelineVersion = pipelineVersionDigest

	var q *project.Quality
	if pl.Pipeline.Name != "" {
		if decoded, err := decodePipelineQuality(pl.Pipeline.Quality); err == nil {
			q = decoded
		} else {
			addGap(assessment.ReasonQualityEvidenceUnavailable, "quality", "pipeline quality declaration is unreadable: "+err.Error())
		}
	}

	// Manifest evidence.
	var manifest *client.ReproducibilityManifest
	manifestID := ""
	var datumResultsHash *string
	if rec.Manifest == nil {
		addGap(assessment.ReasonManifestMissing, "manifest", "producing job reproducibility manifest is unavailable")
	} else {
		manifest = rec.Manifest
		manifestID = manifest.ID
		if manifest.ID == "" || manifestDigest(manifest) != manifest.ID {
			addGap(assessment.ReasonEvidenceDigestMismatch, "manifest", "reproducibility manifest id does not match its content")
		}
		digests.Manifest = assessmentOptString(manifest.ID)
		dr := manifest.DatumResults
		if dr == nil {
			dr = []client.ManifestDatumResult{}
		}
		dig := assessmentDigestJSON(dr)
		datumResultsHash = &dig
		if manifest.JobID != "" && manifest.JobID != rec.ID {
			addGap(assessment.ReasonSubjectMismatch, "manifest", "manifest jobId does not match the producer job")
		}
		if manifest.Pipeline != "" && rec.Pipeline != "" && manifest.Pipeline != rec.Pipeline {
			addGap(assessment.ReasonSubjectMismatch, "manifest", "manifest pipeline does not match the producer job")
		}
		if manifest.PipelineVersion != 0 && rec.Version != 0 && manifest.PipelineVersion != rec.Version {
			addGap(assessment.ReasonSubjectMismatch, "manifest", "manifest pipelineVersion does not match the producer job")
		}
		if manifest.OutputCommit != "" && rec.OutputCommit != "" && manifest.OutputCommit != rec.OutputCommit {
			addGap(assessment.ReasonSubjectMismatch, "manifest", "manifest outputCommit does not match the producer job")
		}
		if manifest.OutputCommit != "" && rec.OutputCommit == "" {
			addGap(assessment.ReasonSubjectMismatch, "manifest", "manifest outputCommit is present for a job with no output commit")
		}
	}

	// Execution plan evidence.
	planHash := rec.ExecutionPlanHash
	planMode := ""
	var planDigest *string
	if rec.ExecutionPlan == nil {
		if planHash == "" {
			addGap(assessment.ReasonExecutionPlanMissing, "executionPlan", "execution plan is unavailable")
		} else {
			addGap(assessment.ReasonExecutionPlanMissing, "executionPlan", "execution plan content is unavailable")
		}
	} else {
		if err := rec.ExecutionPlan.Validate(); err != nil {
			addGap(assessment.ReasonExecutionPlanMissing, "executionPlan", "execution plan is invalid: "+err.Error())
		} else {
			computed := rec.ExecutionPlan.IdentityHash()
			if computed == "" {
				addGap(assessment.ReasonExecutionPlanMissing, "executionPlan", "execution plan has no identity hash")
			} else {
				if rec.ExecutionPlanHash != "" && rec.ExecutionPlanHash != computed {
					addGap(assessment.ReasonEvidenceDigestMismatch, "executionPlan", "recorded executionPlanHash does not match the plan content")
				}
				planHash = computed
				planMode = string(rec.ExecutionPlan.Mode)
				planDigest = assessmentOptString(computed)
				if rec.ExecutionPlan.Pipeline != "" && rec.Pipeline != "" && rec.ExecutionPlan.Pipeline != rec.Pipeline {
					addGap(assessment.ReasonSubjectMismatch, "executionPlan", "execution plan pipeline does not match the producer job")
				}
				if rec.ExecutionPlan.PipelineVersion != 0 && rec.Version != 0 && rec.ExecutionPlan.PipelineVersion != rec.Version {
					addGap(assessment.ReasonSubjectMismatch, "executionPlan", "execution plan pipelineVersion does not match the producer job")
				}
				if rec.ExecutionPlan.SpecCommit != "" && rec.SpecCommit != "" && rec.ExecutionPlan.SpecCommit != rec.SpecCommit {
					addGap(assessment.ReasonSubjectMismatch, "executionPlan", "execution plan specCommit does not match the producer job")
				}
			}
		}
	}
	digests.ExecutionPlan = planDigest

	specCommit := rec.SpecCommit
	if specCommit == "" && rec.ExecutionPlan != nil {
		specCommit = rec.ExecutionPlan.SpecCommit
	}
	if specCommit == "" && manifest != nil {
		specCommit = manifest.PipelineVersionRef
	}
	pipelineVersion := rec.Version
	if pipelineVersion == 0 && rec.ExecutionPlan != nil {
		pipelineVersion = rec.ExecutionPlan.PipelineVersion
	}
	if pipelineVersion == 0 && manifest != nil {
		pipelineVersion = manifest.PipelineVersion
	}
	image := rec.Image
	if image == "" && manifest != nil {
		image = manifest.Image
	}
	if image == "" && rec.Transform != nil {
		image = rec.Transform.Image
	}
	if image == "" && rec.ExecutionPlan != nil {
		image = rec.ExecutionPlan.Image
	}
	var imageDigest *string
	if rec.ImageDigest != nil {
		imageDigest = assessmentOptString(*rec.ImageDigest)
	} else if manifest != nil && manifest.ImageDigest != nil {
		imageDigest = assessmentOptString(*manifest.ImageDigest)
	} else if rec.ExecutionPlan != nil && rec.ExecutionPlan.ImageDigest != nil {
		imageDigest = assessmentOptString(*rec.ExecutionPlan.ImageDigest)
	}
	execIdentityKey := ""
	if rec.ExecutionIdentity != nil {
		execIdentityKey = rec.ExecutionIdentity.Key()
	}
	if execIdentityKey == "" && manifest != nil && manifest.ExecutionIdentity != nil {
		execIdentityKey = manifest.ExecutionIdentity.Key()
	}
	if execIdentityKey == "" && rec.ExecutionPlan != nil {
		if id := computeJobExecutionIdentity(pl, rec); id.Key() != "" {
			execIdentityKey = id.Key()
		}
	}
	outputBranch := defaultBranch
	if rec.ExecutionPlan != nil && rec.ExecutionPlan.OutputBranch != "" {
		outputBranch = rec.ExecutionPlan.OutputBranch
	} else if pl.Pipeline.OutputBranch != "" {
		outputBranch = pl.Pipeline.OutputBranch
	}
	replayOf := rec.ReplayOf
	if replayOf == "" && rec.ExecutionPlan != nil {
		replayOf = rec.ExecutionPlan.ReplayOf
	}
	backfillID := rec.BackfillID
	if backfillID == "" && rec.ExecutionPlan != nil {
		backfillID = rec.ExecutionPlan.BackfillID
	}
	inputBindingVersion := rec.InputBindingVersion
	if inputBindingVersion == 0 && rec.ExecutionPlan != nil && len(rec.ExecutionPlan.Bindings) > 0 {
		inputBindingVersion = inputBindingVersionForAssessment()
	}

	// Quality evidence.
	qres := d.buildAssessmentQuality(rec, q)
	gaps = append(gaps, qres.gaps...)
	if qres.quality.ReportHash != nil {
		digests.QualityReport = qres.quality.ReportHash
	}
	if contract := rec.QualityContract; contract != nil {
		if snap := assessmentContractSnapshot(contract); snap != nil {
			if h := assessmentDigestJSON(snap); h != "" {
				digests.QualityContract = assessmentOptString(h)
			}
		} else if qres.quality.Contract != nil {
			if h := assessmentDigestJSON(qres.quality.Contract); h != "" {
				digests.QualityContract = assessmentOptString(h)
			}
		}
	}

	// Commit evidence.
	var lifecyclePtr *string
	commitProvenance := []string{}
	commitEmpty := false
	commitMissing := false
	commitOpen := false
	recordedLifecycle := ""
	if rec.Outcome != nil {
		recordedLifecycle = rec.Outcome.OutputCommitLifecycle
	}
	if rec.OutputCommit != "" {
		if d != nil && d.store != nil {
			if cm, err := d.store.LoadCommitByID(rec.OutputCommit); err == nil {
				digests.Commit = assessmentOptString(rec.OutputCommit)
				commitProvenance = sortedUniqueCommits(cm.Provenance)
				commitEmpty = cm.Empty
				switch {
				case cm.Lifecycle == client.CommitLifecycleFinished:
					lifecyclePtr = assessmentOptString(assessment.LifecycleFinished)
				case cm.Lifecycle != "":
					lifecyclePtr = assessmentOptString(cm.Lifecycle)
				case cm.Finished:
					lifecyclePtr = assessmentOptString(assessment.LifecycleFinished)
				default:
					// The terminal job record is persisted before the managed
					// commit is finalized; the orchestrator has already fixed
					// the intended terminal disposition on Outcome. Use that
					// resolved lifecycle when present and only report an
					// unfinished commit when no terminal disposition exists.
					switch recordedLifecycle {
					case client.CommitLifecycleFinished, client.CommitLifecycleAbandoned,
						client.CommitLifecycleRetained, client.CommitLifecycleDiscarded:
						lifecyclePtr = assessmentOptString(recordedLifecycle)
					default:
						commitOpen = true
					}
				}
			} else {
				commitMissing = true
			}
		} else {
			commitMissing = true
		}
	}

	// Artifact manifest evidence.
	artifactManifest := assessment.ArtifactManifest{Available: false, Digest: nil, Count: 0}
	if d != nil && d.state != "" {
		am, aerr := d.loadArtifactManifest(rec.ID)
		if aerr != nil {
			artifactManifest.Available = false
			if len(rec.ArtifactDeclarations) > 0 {
				addGap(assessment.ReasonArtifactManifestMissing, "artifactManifest", "artifact manifest is unreadable")
			}
		} else if am != nil {
			artifactManifest.Available = true
			artifactManifest.Count = len(am.Artifacts)
			if raw, rerr := os.ReadFile(d.artifactManifestPath(rec.ID)); rerr == nil {
				dig := assessmentDigestBytes(raw)
				artifactManifest.Digest = &dig
				digests.ArtifactManifest = &dig
			} else if h := assessmentDigestJSON(am); h != "" {
				artifactManifest.Digest = assessmentOptString(h)
				digests.ArtifactManifest = assessmentOptString(h)
			}
			if am.JobID != "" && am.JobID != rec.ID {
				addGap(assessment.ReasonSubjectMismatch, "artifactManifest", "artifact manifest jobId does not match the producer job")
			}
			if am.OutputCommit != "" && rec.OutputCommit != "" && am.OutputCommit != rec.OutputCommit {
				addGap(assessment.ReasonSubjectMismatch, "artifactManifest", "artifact manifest outputCommit does not match the producer job")
			}
		} else if len(rec.ArtifactDeclarations) > 0 {
			addGap(assessment.ReasonArtifactManifestMissing, "artifactManifest", "declared artifacts have no durable artifact manifest")
		}
	}

	// Provenance bindings.
	bindings := []assessment.InputBinding{}
	if len(rec.InputBindings) > 0 {
		for _, b := range rec.InputBindings {
			p := append([]int{}, b.Path...)
			bindings = append(bindings, assessment.InputBinding{
				Path: p, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
			})
		}
	} else if rec.ExecutionPlan != nil && len(rec.ExecutionPlan.Bindings) > 0 {
		for _, b := range rec.ExecutionPlan.Bindings {
			bindings = append(bindings, assessment.InputBinding{
				Path: append([]int{}, b.Path...), Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
			})
		}
	} else if manifest != nil {
		for _, in := range manifest.Inputs {
			bindings = append(bindings, assessment.InputBinding{
				Path: append([]int{}, in.Path...), Key: in.Key, Name: in.Name, Repo: in.Repo, Branch: in.Branch, Commit: in.Commit,
			})
		}
	}
	inputCommits := rec.InputCommits
	if len(inputCommits) == 0 && manifest != nil {
		inputCommits = manifest.InputCommits
	}

	// Datums.
	total, processed, recovered, failed, skipped := assessmentDatumCounts(rec)
	retried, maxTries := 0, 0
	if manifest != nil {
		retried = manifest.Datums.Retried
		maxTries = manifest.Datums.MaxTries
	}

	// Execution.
	execState := rec.State
	execOutcome := ""
	if rec.Outcome != nil && rec.Outcome.Execution != "" {
		execOutcome = rec.Outcome.Execution
	} else {
		execOutcome = executionOutcome(rec)
	}
	zeroDatumCategory := ""
	if d != nil && d.state != "" && strings.TrimSpace(rec.ID) != "" {
		if zd, err := loadZeroDatumOutcome(d.jobDir(rec.ID)); err == nil {
			switch zd.Category {
			case zeroDatumCategoryLegitimateEmpty, zeroDatumCategoryUnresolvedPairing,
				zeroDatumCategoryConfiguredEmpty, zeroDatumCategoryViolating:
				zeroDatumCategory = string(zd.Category)
			}
		}
	}
	startedAt := firstNonEmpty(rec.ExecutionStarted, rec.Started)

	// Publication disposition.
	pubOutcome := ""
	pubReason := ""
	var quarantine *assessment.QuarantineEvidence
	if rec.Outcome != nil {
		if rec.Outcome.Publication != "" {
			pubOutcome = rec.Outcome.Publication
		}
		pubReason = assessmentBounded(rec.Outcome.PublicationReason, 512)
		if rec.Outcome.Quarantine != nil {
			quarantine = assessmentQuarantineEvidence(rec.Outcome.Quarantine)
		}
	}
	if pubOutcome == "" {
		pubOutcome = publicationOutcomeDefault(rec)
	}
	if quarantine == nil && rec.Quality != nil && rec.Quality.Quarantine != nil {
		quarantine = assessmentQuarantineEvidence(rec.Quality.Quarantine)
	}
	if pubOutcome == "" {
		pubOutcome = "suppressed"
	}

	// Policy snapshot.
	policy := client.LiveSideEffectPolicy()
	if d != nil || rec != nil {
		policy = effectiveSideEffectPolicyForJob(rec)
	}
	historical := jobIsHistoricalRec(rec) || policy.Historical
	partialPolicy := "none"
	if rec.Outcome != nil && rec.Outcome.PartialOutputPolicy != "" {
		partialPolicy = rec.Outcome.PartialOutputPolicy
	} else if q != nil {
		partialPolicy = project.ResolvePartialOutputPolicy(q)
		if partialPolicy == "" {
			partialPolicy = "none"
		}
	}
	switch partialPolicy {
	case "publish", "retain", "quarantine", "none":
	default:
		partialPolicy = "none"
	}
	liveDedup := policy.DedupMode == client.DedupModeLive || policy.DedupMode == ""
	policySnapshot := assessment.PublicationPolicy{
		RequireValidEvidence: true,
		Historical:           historical,
		QualityRequired:      qres.quality.Required,
		QualityPolicyHash:    qres.quality.PolicyHash,
		PartialOutputPolicy:  partialPolicy,
		Quarantine:           assessmentQuarantinePolicy(q),
		SideEffects: assessment.PolicySideEffects{
			Egress:     policy.EgressEnabled,
			Downstream: policy.DownstreamEnabled,
			LiveDedup:  liveDedup,
			Stats:      policy.StatsEnabled,
			Health:     policy.PipelineStateMutationsEnabled,
		},
	}

	// Stable gap ordering/deduplication.
	sort.Slice(gaps, func(i, j int) bool {
		if gaps[i].Code != gaps[j].Code {
			return gaps[i].Code < gaps[j].Code
		}
		if gaps[i].Source != gaps[j].Source {
			return gaps[i].Source < gaps[j].Source
		}
		return gaps[i].Message < gaps[j].Message
	})
	uniqGaps := make([]assessment.Gap, 0, len(gaps))
	seenGap := map[string]bool{}
	for _, g := range gaps {
		key := g.Code + "\x00" + g.Source + "\x00" + g.Message
		if seenGap[key] {
			continue
		}
		seenGap[key] = true
		uniqGaps = append(uniqGaps, g)
	}

	assessedAt := firstNonEmpty(rec.Finished, rec.Started)
	pipelineVersionForSubject := pipelineVersion
	if pipelineVersionForSubject < 1 {
		// Schema requires a positive pipelineVersion; a missing archived
		// version is already an explicit evidence gap.
		if pipelineVersionForSubject < 1 {
			pipelineVersionForSubject = 1
		}
	}
	subjectRepo := rec.Pipeline
	if manifest != nil && subjectRepo == "" {
		subjectRepo = manifest.Pipeline
	}
	a := assessment.Assessment{
		SchemaVersion: assessment.SchemaVersion,
		RulesVersion:  assessment.RulesVersion,
		AssessedAt:    assessedAt,
		Subject: assessment.Subject{
			Repo:                 subjectRepo,
			Pipeline:             rec.Pipeline,
			PipelineVersion:      pipelineVersionForSubject,
			SpecCommit:           specCommit,
			JobID:                rec.ID,
			OutputCommit:         rec.OutputCommit,
			OutputBranch:         outputBranch,
			ExecutionPlanHash:    planHash,
			ExecutionPlanMode:    planMode,
			ExecutionIdentityKey: execIdentityKey,
			ManifestID:           manifestID,
			Image:                image,
			ImageDigest:          imageDigest,
			InputBindingVersion:  inputBindingVersion,
			ReplayOf:             replayOf,
			BackfillID:           backfillID,
		},
		Execution: assessment.Execution{
			State:             execState,
			Outcome:           execOutcome,
			Reason:            assessmentBounded(rec.Reason, 1024),
			StartedAt:         startedAt,
			FinishedAt:        rec.Finished,
			TimedOut:          rec.TimedOut,
			ZeroDatumCategory: zeroDatumCategory,
		},
		Datums: assessment.Datums{
			Total:            total,
			Processed:        processed,
			Recovered:        recovered,
			Failed:           failed,
			Skipped:          skipped,
			Retried:          retried,
			MaxTries:         maxTries,
			PartialOutput:    promotionProducerPartialOutput(rec),
			DatumResultsHash: datumResultsHash,
		},
		Quality: qres.quality,
		Provenance: assessment.Provenance{
			InputBindings:    bindings,
			InputCommits:     sortedUniqueCommits(inputCommits),
			CommitProvenance: commitProvenance,
			ArtifactManifest: artifactManifest,
		},
		PublicationPolicy: policySnapshot,
		Publication: assessment.Publication{
			Outcome:               pubOutcome,
			OutputCommitLifecycle: lifecyclePtr,
			Reason:                pubReason,
			Quarantine:            quarantine,
		},
		Evidence: assessment.Evidence{
			Complete: len(uniqGaps) == 0,
			Gaps:     uniqGaps,
			Digests:  digests,
		},
	}
	a.SetClassificationHints(commitMissing, commitOpen, commitEmpty)
	assessment.Classify(&a)
	a.Normalize()
	if err := a.Seal(); err != nil {
		return assessment.Assessment{}, err
	}
	if err := assessment.Validate(&a); err != nil {
		return assessment.Assessment{}, err
	}
	return a, nil
}

// inputBindingVersionForAssessment returns the shared binding schema
// version without importing the execution package into the builder's
// subject construction unnecessarily.
func inputBindingVersionForAssessment() int { return inputBindingsVersion }
