package main

// Persistence and settlement integration for immutable producer dispositions.
//
// A disposition record is written once per (output commit, producer) under
// <state>/dispositions/<outputCommit>/<producer>.json. It is derived from
// durable job/commit/quality/manifest evidence, sealed with a deterministic
// id and recordHash, and written atomically (temp + fsync + no-clobber link)
// before the terminal job record or the managed output revision becomes
// visible. Existing identical records are an idempotent success; differing
// bytes for the same key are an integrity conflict and are never overwritten.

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
	"sandman/internal/disposition"
	"sandman/internal/project"
	"sandman/internal/quality"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

// errDispositionConflict reports differing disposition bytes for an existing
// key. The existing sealed record is authoritative and never rewritten.
var errDispositionConflict = errors.New("producer disposition integrity conflict")

func dispositionOptString(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func dispositionDigestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func dispositionDigestJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return dispositionDigestBytes(b)
}

// dispositionCommitDigestValue hashes the stable identity fields of the
// managed output commit. File ops and lifecycle transitions change during
// publication, so they are intentionally excluded: the digest anchors the
// commit identity, while record and lifecycle consistency checks read the
// commit record directly.
func dispositionCommitDigestValue(cm *store.CommitRec) string {
	if cm == nil {
		return ""
	}
	return dispositionDigestJSON(struct {
		ID              string `json:"id"`
		Repo            string `json:"repo"`
		Branch          string `json:"branch"`
		ParentID        string `json:"parentId,omitempty"`
		Description     string `json:"description,omitempty"`
		CreatedAt       string `json:"createdAt,omitempty"`
		ManagedJobID    string `json:"managedJobId,omitempty"`
		ManagedPipeline string `json:"managedPipeline,omitempty"`
	}{
		ID: cm.ID, Repo: cm.Repo, Branch: cm.Branch, ParentID: cm.ParentID,
		Description: cm.Description, CreatedAt: cm.CreatedAt,
		ManagedJobID: cm.ManagedJobID, ManagedPipeline: cm.ManagedPipeline,
	})
}

func (d *daemon) dispositionsRoot() string {
	return filepath.Join(d.state, stateinventory.RootDispositions)
}

func dispositionCommitDir(d *daemon, outputCommit string) string {
	if !storeValidJobID(outputCommit) {
		return ""
	}
	return filepath.Join(d.dispositionsRoot(), outputCommit)
}

func dispositionExpectedFileName(producerKind, producerID string) string {
	switch producerKind {
	case disposition.ProducerJob, disposition.ProducerManualRun:
		return "job-" + producerID + ".json"
	case disposition.ProducerManualCommit:
		return "manual.json"
	default:
		return ""
	}
}

// dispositionPath returns the immutable record path for one producer. Every
// path segment is validated before construction and the resulting path must
// remain directly under the registered dispositions root; callers can never
// select another file or an outside path through a crafted kind/id/filename.
func (d *daemon) dispositionPath(repo, outputCommit, producerKind, producerID, fileName string) string {
	if d == nil || strings.TrimSpace(d.state) == "" {
		return ""
	}
	if !storeValidJobID(repo) || !storeValidJobID(outputCommit) || !storeValidJobID(producerID) || !storeValidJobID(fileName) {
		return ""
	}
	if expected := dispositionExpectedFileName(producerKind, producerID); expected == "" || expected != fileName {
		return ""
	}
	dir := dispositionCommitDir(d, outputCommit)
	if dir == "" {
		return ""
	}
	root := d.dispositionsRoot()
	p := filepath.Join(dir, fileName)
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.Count(rel, string(filepath.Separator)) != 1 {
		return ""
	}
	if filepath.Dir(p) != dir {
		return ""
	}
	return p
}

// rejectSymlinkComponents refuses to read or write a disposition record when
// the dispositions root, commit directory, or record path is a symlink or has
// an unexpected non-directory type. The writer never follows a symlink.
func rejectSymlinkComponents(path string, dirs []string) error {
	for _, dir := range dirs {
		info, err := os.Lstat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("producer disposition path %s is a symlink", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("producer disposition path %s is not a directory", dir)
		}
	}
	if path != "" {
		info, err := os.Lstat(path)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("producer disposition path %s is a symlink", path)
			}
			if info.IsDir() {
				return fmt.Errorf("producer disposition path %s is a directory", path)
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func dispositionFileName(rec *disposition.Record) string {
	return rec.FileName()
}

// loadProducerDisposition reads and strictly verifies one persisted record.
func (d *daemon) loadProducerDisposition(repo, outputCommit, producerKind, producerID, fileName string) (*disposition.Record, []byte, error) {
	path := d.dispositionPath(repo, outputCommit, producerKind, producerID, fileName)
	if path == "" {
		return nil, nil, fmt.Errorf("producer disposition: invalid subject %q/%q", repo, outputCommit)
	}
	if err := rejectSymlinkComponents(path, []string{d.dispositionsRoot(), filepath.Dir(path)}); err != nil {
		return nil, nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	// Classify unsupported schema/format before strict field validation so a
	// newer-version record is always refused as unsupported (never reported
	// as corrupt or overwritten) even when its schema has new required fields.
	var header struct {
		SchemaVersion int    `json:"schemaVersion"`
		Format        string `json:"format"`
	}
	if json.Unmarshal(b, &header) == nil {
		if header.SchemaVersion != 0 && header.SchemaVersion != disposition.SchemaVersion {
			return nil, nil, fmt.Errorf("producer disposition %s: unsupported schemaVersion %d (want %d)", path, header.SchemaVersion, disposition.SchemaVersion)
		}
		if header.Format != "" && header.Format != disposition.Format {
			return nil, nil, fmt.Errorf("producer disposition %s: unsupported format %q", path, header.Format)
		}
	}
	rec, err := disposition.Decode(b)
	if err != nil {
		return nil, nil, fmt.Errorf("producer disposition %s: %w", path, err)
	}
	if rec.Repo != repo || rec.OutputCommit != outputCommit {
		return nil, nil, fmt.Errorf("producer disposition %s: subject mismatch repo=%q outputCommit=%q", path, rec.Repo, rec.OutputCommit)
	}
	if rec.FileName() != fileName {
		return nil, nil, fmt.Errorf("producer disposition %s: producer filename %q mismatch", path, rec.FileName())
	}
	return rec, b, nil
}

// findProducerDispositionAt loads the single disposition for a job producer.
func (d *daemon) loadJobProducerDisposition(repo, outputCommit, jobID string) (*disposition.Record, []byte, error) {
	return d.loadProducerDisposition(repo, outputCommit, disposition.ProducerJob, jobID, "job-"+jobID+".json")
}

// saveProducerDisposition persists one immutable disposition with write-once
// semantics. Existing identical hashes are idempotent; differing bytes/hashes
// are an integrity conflict and never overwritten.
func (d *daemon) saveProducerDisposition(rec *disposition.Record) ([]byte, error) {
	if rec == nil {
		return nil, fmt.Errorf("producer disposition: nil document")
	}
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		return nil, err
	}
	if err := disposition.Validate(rec); err != nil {
		return nil, err
	}
	fileName := dispositionFileName(rec)
	producerID := disposition.ProducerID(rec.Producer.Kind, rec.Producer.JobID, rec.OutputCommit)
	path := d.dispositionPath(rec.Repo, rec.OutputCommit, rec.Producer.Kind, producerID, fileName)
	if path == "" {
		return nil, fmt.Errorf("producer disposition: invalid path identity for commit %q producer %q", rec.OutputCommit, producerID)
	}
	b, err := disposition.CanonicalJSON(*rec)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if existing, existingBytes, rerr := d.loadProducerDisposition(rec.Repo, rec.OutputCommit, rec.Producer.Kind, producerID, fileName); rerr == nil {
		if existing.RecordHash == rec.RecordHash && existing.ID == rec.ID {
			return existingBytes, nil
		}
		return nil, fmt.Errorf("%w: commit %s producer %s already has disposition %s (%s), refusing %s (%s)",
			errDispositionConflict, rec.OutputCommit, producerID, existing.ID, existing.RecordHash, rec.ID, rec.RecordHash)
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: existing disposition for commit %s is unreadable: %v", errDispositionConflict, rec.OutputCommit, rerr)
	}
	dir := filepath.Dir(path)
	if err := rejectSymlinkComponents("", []string{d.dispositionsRoot(), dir}); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("producer disposition: create directory: %w", err)
	}
	if err := rejectSymlinkComponents("", []string{d.dispositionsRoot(), dir}); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return nil, fmt.Errorf("producer disposition: create temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("producer disposition: chmod temp: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("producer disposition: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("producer disposition: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("producer disposition: close temp: %w", err)
	}
	if err := os.Link(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		if existing, existingBytes, rerr := d.loadProducerDisposition(rec.Repo, rec.OutputCommit, rec.Producer.Kind, producerID, fileName); rerr == nil {
			if existing.RecordHash == rec.RecordHash && existing.ID == rec.ID {
				return existingBytes, nil
			}
			return nil, fmt.Errorf("%w: commit %s disposition write conflicted with existing record", errDispositionConflict, rec.OutputCommit)
		}
		return nil, fmt.Errorf("producer disposition: commit %s/%s: %w", rec.OutputCommit, fileName, err)
	}
	_ = os.Remove(tmpName)
	if df, derr := os.Open(dir); derr == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return b, nil
}

// cloneJobForDisposition copies the job record fields the disposition
// builder mutates (outcome pointer).
func cloneJobForDisposition(rec *jobRec) jobRec {
	cp := *rec
	cp.Outcome = cloneJobOutcome(rec.Outcome)
	return cp
}

// projectedTerminalJob returns a terminal projection of rec without parsing
// or writing it. Success publication uses it before the managed commit becomes
// visible so the disposition can be sealed before revision visibility.
func projectedTerminalJob(rec *jobRec, state, reason, finished string) jobRec {
	cp := cloneJobForDisposition(rec)
	cp.State = state
	if reason != "" {
		cp.Reason = reason
	}
	cp.Finished = finished
	return cp
}

type dispositionJobDigest struct {
	ID                string                    `json:"id"`
	Pipeline          string                    `json:"pipeline"`
	State             string                    `json:"state"`
	Reason            string                    `json:"reason,omitempty"`
	OutputCommit      string                    `json:"outputCommit,omitempty"`
	Started           string                    `json:"started,omitempty"`
	ExecutionStarted  string                    `json:"executionStarted,omitempty"`
	Finished          string                    `json:"finished,omitempty"`
	Version           int                       `json:"version,omitempty"`
	SpecCommit        string                    `json:"specCommit,omitempty"`
	Manual            bool                      `json:"manual,omitempty"`
	Processed         int                       `json:"processed"`
	Recovered         int                       `json:"recovered"`
	Failed            int                       `json:"failed"`
	Skipped           int                       `json:"skipped"`
	Outcome           *client.JobOutcome        `json:"outcome,omitempty"`
	Quality           *client.JobQuality        `json:"quality,omitempty"`
	QualityContract   *quality.Contract         `json:"qualityContract,omitempty"`
	ExecutionIdentity *client.ExecutionIdentity `json:"executionIdentity,omitempty"`
	ExecutionPlanHash string                    `json:"executionPlanHash,omitempty"`
}

func dispositionJobDigestValue(rec *jobRec) string {
	outcome := cloneJobOutcome(rec.Outcome)
	planHash := rec.ExecutionPlanHash
	if planHash == "" && rec.ExecutionPlan != nil {
		planHash = rec.ExecutionPlan.IdentityHash()
	}
	return dispositionDigestJSON(dispositionJobDigest{
		ID: rec.ID, Pipeline: rec.Pipeline, State: rec.State, Reason: rec.Reason,
		OutputCommit: rec.OutputCommit, Started: rec.Started,
		ExecutionStarted: rec.ExecutionStarted, Finished: rec.Finished,
		Version: rec.Version, SpecCommit: rec.SpecCommit, Manual: rec.Manual,
		Processed: rec.Processed, Recovered: rec.Recovered, Failed: rec.Failed, Skipped: rec.Skipped,
		Outcome: outcome, Quality: cloneJobQuality(rec.Quality),
		QualityContract: rec.QualityContract, ExecutionIdentity: rec.ExecutionIdentity,
		ExecutionPlanHash: planHash,
	})
}

// loadDispositionPipelineQuality decodes the archived pipeline quality
// declaration for a job, returning nil when it is absent or unreadable.
func loadDispositionPipelineQuality(d *daemon, rec *jobRec) *project.Quality {
	if d == nil || rec == nil || rec.Pipeline == "" || rec.Version <= 0 || d.state == "" {
		return nil
	}
	raw, err := os.ReadFile(d.versionPath(rec.Pipeline, rec.Version))
	if err != nil {
		return nil
	}
	var loaded pipelineRec
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil
	}
	q, err := decodePipelineQuality(loaded.Pipeline.Quality)
	if err != nil {
		return nil
	}
	return q
}

// buildProducerDispositionRecord derives the deterministic disposition for a
// terminal job with an output commit. It reads no wall clock.
func (d *daemon) buildProducerDispositionRecord(rec *jobRec) (disposition.Record, error) {
	return d.buildProducerDispositionRecordSource(rec, disposition.SourceSettlement, true)
}

// buildProducerDispositionRecordSource derives the deterministic disposition
// for a terminal job with an output commit, recording source and optionally
// materializing the revision assessment (settlement writes it; backfill only
// uses an already-persisted matching assessment and never writes one).
func (d *daemon) buildProducerDispositionRecordSource(rec *jobRec, source string, writeAssessment bool) (disposition.Record, error) {
	if source == "" {
		source = disposition.SourceSettlement
	}
	cp := cloneJobForDisposition(rec)
	finalizeJobOutcome(&cp)
	if cp.Manifest == nil {
		cp.Manifest = d.buildJobManifest(&cp)
	}
	if cp.AssessmentID == "" || cp.AssessmentHash == "" {
		if writeAssessment {
			if err := d.ensureRevisionAssessment(&cp); err != nil {
				return disposition.Record{}, err
			}
			rec.AssessmentID = cp.AssessmentID
			rec.AssessmentHash = cp.AssessmentHash
		} else if d != nil && d.state != "" {
			if existing, _, err := d.loadRevisionAssessment(cp.ID); err == nil && assessmentDocumentMatchesJob(existing, &cp) {
				cp.AssessmentID = existing.ID
				cp.AssessmentHash = existing.AssessmentHash
			}
		}
	}
	if !terminalJobState(cp.State) {
		return disposition.Record{}, fmt.Errorf("producer disposition: job %s state %q is not terminal", cp.ID, cp.State)
	}
	if cp.OutputCommit == "" || !storeValidJobID(cp.ID) {
		return disposition.Record{}, fmt.Errorf("producer disposition: job %s has no valid output commit/job id", cp.ID)
	}

	var cm *store.CommitRec
	if d.store != nil {
		if loaded, err := d.store.LoadCommitByID(cp.OutputCommit); err == nil {
			cm = loaded
		}
	}
	repo := cp.Pipeline
	outputBranch := defaultBranch
	commitDigest := (*string)(nil)
	if cm != nil {
		if cm.Repo != "" {
			repo = cm.Repo
		}
		if cm.Branch != "" {
			outputBranch = cm.Branch
		}
		commitDigest = dispositionOptString(dispositionCommitDigestValue(cm))
	}
	if !storeValidJobID(repo) {
		repo = cp.Pipeline
	}
	if !storeValidJobID(repo) {
		return disposition.Record{}, fmt.Errorf("producer disposition: job %s repo %q is invalid", cp.ID, repo)
	}

	// Quality evidence classification.
	qdecl := loadDispositionPipelineQuality(d, &cp)
	qres := d.buildAssessmentQuality(&cp, qdecl)
	qualityRec := disposition.Quality{
		EvidenceState:            qres.quality.EvidenceState,
		Required:                 qres.quality.Required,
		Declared:                 qres.quality.Declared,
		PolicyHash:               qres.quality.PolicyHash,
		ReportHash:               qres.quality.ReportHash,
		ReportAvailable:          qres.quality.ReportAvailable,
		ProtectedMirrorAvailable: qres.quality.ProtectedMirrorAvailable,
		FailedChecks:             append([]string{}, qres.quality.FailedChecks...),
	}
	if qres.quality.Contract != nil {
		qualityRec.ContractOutcome = qres.quality.Contract.Outcome
	}
	if qualityRec.EvidenceState == "" {
		qualityRec.EvidenceState = disposition.QualityAbsentPolicy
	}
	if qualityRec.FailedChecks == nil {
		qualityRec.FailedChecks = []string{}
	}

	// Publication evidence.
	if cp.Outcome == nil {
		finalizeJobOutcome(&cp)
	}
	pubOutcome := cp.Outcome.Publication
	if pubOutcome == "" {
		pubOutcome = publicationOutcomeDefault(&cp)
	}
	lifecycle := cp.Outcome.OutputCommitLifecycle
	if lifecycle == "" {
		lifecycle = dispositionLifecycleForPublication(pubOutcome, cp.OutputCommit)
	}
	var quarantine *disposition.Quarantine
	if cp.Outcome.Quarantine != nil {
		q := cp.Outcome.Quarantine
		quarantine = &disposition.Quarantine{
			Enabled: q.Enabled, Policy: q.Policy, Attempted: q.Attempted,
			Repository: q.Repository, Branch: q.Branch, PathPrefix: q.PathPrefix,
			Commit: q.Commit, Error: assessmentBounded(q.Error, 512),
		}
	} else if cp.Quality != nil && cp.Quality.Quarantine != nil {
		q := cp.Quality.Quarantine
		quarantine = &disposition.Quarantine{
			Enabled: q.Enabled, Policy: q.Policy, Attempted: q.Attempted,
			Repository: q.Repository, Branch: q.Branch, PathPrefix: q.PathPrefix,
			Commit: q.Commit, Error: assessmentBounded(q.Error, 512),
		}
	}
	pub := disposition.Publication{
		Outcome:               pubOutcome,
		OutputCommitLifecycle: lifecycle,
		PartialOutputPolicy:   cp.Outcome.PartialOutputPolicy,
		Reason:                assessmentBounded(cp.Outcome.PublicationReason, 512),
		Quarantine:            quarantine,
	}
	if pub.Outcome == "" {
		pub.Outcome = disposition.PubUnknown
	}
	if pub.OutputCommitLifecycle == "" {
		pub.OutputCommitLifecycle = disposition.LifecycleUnknown
	}

	// Datums and execution.
	total, processed, recovered, failed, skipped := assessmentDatumCounts(&cp)
	partialOutput := promotionProducerPartialOutput(&cp)
	datums := disposition.Datums{
		Total: total, Processed: processed, Recovered: recovered,
		Failed: failed, Skipped: skipped, PartialOutput: partialOutput,
	}
	execOutcome := executionOutcome(&cp)
	if execOutcome == "" {
		execOutcome = "failure"
	}
	execReason := assessmentBounded(cp.Reason, 1024)

	completeness, primaryCode, primaryMessage, blocking := classifyDisposition(&cp, qualityRec, pub, partialOutput, execOutcome)

	// Inputs and bindings.
	bindings := []disposition.Binding{}
	if len(cp.InputBindings) > 0 {
		for _, b := range cp.InputBindings {
			bindings = append(bindings, disposition.Binding{
				Path: append([]int{}, b.Path...), Key: b.Key, Name: b.Name,
				Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
			})
		}
	} else if cp.ExecutionPlan != nil && len(cp.ExecutionPlan.Bindings) > 0 {
		for _, b := range cp.ExecutionPlan.Bindings {
			bindings = append(bindings, disposition.Binding{
				Path: append([]int{}, b.Path...), Key: b.Key, Name: b.Name,
				Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
			})
		}
	} else if cp.Manifest != nil {
		for _, in := range cp.Manifest.Inputs {
			bindings = append(bindings, disposition.Binding{
				Path: append([]int{}, in.Path...), Key: in.Key, Name: in.Name,
				Repo: in.Repo, Branch: in.Branch, Commit: in.Commit,
			})
		}
	}
	for i := range bindings {
		if bindings[i].Path == nil {
			bindings[i].Path = []int{}
		}
	}
	inputCommits := cp.InputCommits
	if len(inputCommits) == 0 && cp.Manifest != nil {
		inputCommits = cp.Manifest.InputCommits
	}
	inputCommits = sortedUniqueCommits(inputCommits)
	bindingsDigest := dispositionDigestJSON(bindings)

	// Digests.
	digests := disposition.Digests{
		Scheme:           disposition.DigestScheme,
		Commit:           commitDigest,
		Job:              dispositionOptString(dispositionJobDigestValue(&cp)),
		Manifest:         nil,
		QualityReport:    qualityRec.ReportHash,
		ProtectedMirror:  nil,
		AssessmentID:     cp.AssessmentID,
		AssessmentHash:   cp.AssessmentHash,
		PipelineVersion:  nil,
		ArtifactManifest: nil,
		Bindings:         dispositionOptString(bindingsDigest),
	}
	if cp.Manifest != nil && cp.Manifest.ID != "" {
		digests.Manifest = dispositionOptString(cp.Manifest.ID)
	} else if cp.Manifest != nil {
		digests.Manifest = dispositionOptString(manifestDigest(cp.Manifest))
	}
	if qualityRec.ProtectedMirrorAvailable {
		digests.ProtectedMirror = qualityRec.ReportHash
	}
	if cp.Version > 0 && cp.Pipeline != "" && d.state != "" {
		if raw, err := os.ReadFile(d.versionPath(cp.Pipeline, cp.Version)); err == nil && len(raw) > 0 {
			digests.PipelineVersion = dispositionOptString(dispositionDigestBytes(raw))
		}
	}
	if d.state != "" {
		if am, err := d.loadArtifactManifest(cp.ID); err == nil && am != nil {
			if raw, rerr := os.ReadFile(d.artifactManifestPath(cp.ID)); rerr == nil && len(raw) > 0 {
				digests.ArtifactManifest = dispositionOptString(dispositionDigestBytes(raw))
			} else {
				digests.ArtifactManifest = dispositionOptString(dispositionDigestJSON(am))
			}
		}
	}

	// Producer identity fields.
	specCommit := cp.SpecCommit
	if specCommit == "" && cp.ExecutionPlan != nil {
		specCommit = cp.ExecutionPlan.SpecCommit
	}
	if specCommit == "" && cp.Manifest != nil {
		specCommit = cp.Manifest.PipelineVersionRef
	}
	planHash := cp.ExecutionPlanHash
	if planHash == "" && cp.ExecutionPlan != nil {
		planHash = cp.ExecutionPlan.IdentityHash()
	}
	execIdentityKey := ""
	if cp.ExecutionIdentity != nil {
		execIdentityKey = cp.ExecutionIdentity.Key()
	}
	if execIdentityKey == "" && cp.ExecutionPlan != nil && d != nil {
		if v, err := d.replayPipelineVersion(&cp); err == nil {
			execIdentityKey = computeJobExecutionIdentity(v, &cp).Key()
		}
	}
	replayOf := cp.ReplayOf
	if replayOf == "" && cp.ExecutionPlan != nil {
		replayOf = cp.ExecutionPlan.ReplayOf
	}
	backfillID := cp.BackfillID
	if backfillID == "" && cp.ExecutionPlan != nil {
		backfillID = cp.ExecutionPlan.BackfillID
	}

	timestamps := disposition.Timestamps{
		StartedAt:  firstNonEmpty(cp.ExecutionStarted, cp.Started),
		FinishedAt: cp.Finished,
	}
	recordedAt := ""
	if cm != nil {
		timestamps.CommittedAt = cm.CreatedAt
		timestamps.LifecycleAt = cm.LifecycleAt
	}
	recordedAt = firstNonEmpty(cp.Finished, timestamps.CommittedAt, timestamps.LifecycleAt)
	timestamps.RecordedAt = recordedAt
	timestampSource := ""
	if recordedAt == "" {
		timestampSource = "unknown"
	}

	doc := disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          repo,
		OutputCommit:  cp.OutputCommit,
		OutputBranch:  outputBranch,
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind:                 disposition.ProducerJob,
			JobID:                cp.ID,
			Pipeline:             cp.Pipeline,
			PipelineVersion:      cp.Version,
			SpecCommit:           specCommit,
			ExecutionPlanHash:    planHash,
			ExecutionIdentityKey: execIdentityKey,
			ManualRun:            cp.Manual,
			ReplayOf:             replayOf,
			BackfillID:           backfillID,
		},
		Execution: disposition.Execution{
			State:    cp.State,
			Outcome:  execOutcome,
			Reason:   execReason,
			TimedOut: cp.TimedOut,
			Datums:   datums,
		},
		Completeness: completeness,
		Reason: disposition.Reason{
			Code:    primaryCode,
			Message: assessmentBounded(primaryMessage, 512),
		},
		BlockingReasons: blocking,
		Publication:     pub,
		Quality:         qualityRec,
		Inputs: disposition.Inputs{
			Bindings:       bindings,
			InputCommits:   inputCommits,
			BindingsDigest: bindingsDigest,
		},
		Digests:    digests,
		Timestamps: timestamps,
		Source:     source,
	}
	if timestampSource != "" {
		doc.TimestampSource = timestampSource
	}
	doc.Normalize()
	if err := doc.Seal(); err != nil {
		return disposition.Record{}, err
	}
	if err := disposition.Validate(&doc); err != nil {
		return disposition.Record{}, err
	}
	return doc, nil
}

func dispositionLifecycleForPublication(pub, outputCommit string) string {
	switch pub {
	case client.PublicationOutcomeRetained:
		return disposition.LifecycleRetained
	case client.PublicationOutcomeQuarantined, client.PublicationOutcomeSuppressed:
		if outputCommit != "" {
			return disposition.LifecycleAbandoned
		}
	case client.PublicationOutcomePublished:
		if outputCommit != "" {
			return disposition.LifecycleFinished
		}
	}
	return disposition.LifecycleUnknown
}

// classifyDisposition derives completeness, primary reason, and sorted
// blocking reason codes from terminal evidence.
func classifyDisposition(rec *jobRec, quality disposition.Quality, pub disposition.Publication, partial bool, execOutcome string) (completeness, code, message string, blocking []string) {
	seen := map[string]bool{}
	add := func(c string) {
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		blocking = append(blocking, c)
	}
	publishedFinished := pub.Outcome == disposition.PubPublished && pub.OutputCommitLifecycle == disposition.LifecycleFinished
	qualityRejected := quality.EvidenceState == disposition.QualityFailed ||
		(rec.Quality != nil && !rec.Quality.Passed && rec.Quality.State != client.QualityStateUnavailable)
	outputExists := rec.OutputCommit != ""

	switch rec.State {
	case stateSuccess:
		if qualityRejected {
			add("quality_rejected")
			if outputExists && !publishedFinished {
				add("not_published")
			}
			return disposition.CompletenessFailed, "quality_rejected", "quality gate rejected the produced revision", sortedBlocking(blocking)
		}
		if partial {
			add("partial_output")
			add("producer_failed")
			return disposition.CompletenessPartial, "partial_output", "partial output revision", sortedBlocking(blocking)
		}
		if !publishedFinished {
			add("not_published")
			return disposition.CompletenessFailed, "not_published", "producer revision was not published", sortedBlocking(blocking)
		}
		return disposition.CompletenessComplete, "producer_complete", "producer published a complete revision", []string{}
	case stateKilled:
		if qualityRejected {
			// Cancellation/kill precedence retains producer state as primary.
		}
		primary := "producer_cancelled"
		msg := "producer execution was cancelled"
		if rec.TimedOut {
			primary = "producer_killed"
			msg = "producer execution exceeded its deadline"
			add("timeout")
		}
		add("producer_killed")
		if primary == "producer_cancelled" {
			add("producer_cancelled")
		}
		if outputExists && !publishedFinished {
			add("not_published")
		}
		return disposition.CompletenessAbandoned, primary, msg, sortedBlocking(blocking)
	case stateSkipped:
		add("producer_skipped")
		if qualityRejected {
			add("quality_rejected")
		}
		return disposition.CompletenessFailed, "producer_skipped", "producer execution was skipped", sortedBlocking(blocking)
	case stateFailure:
		if qualityRejected {
			if partial {
				add("partial_output")
				add("producer_failed")
				add("quality_rejected")
				return disposition.CompletenessPartial, "partial_output", "partial output rejected by quality gate", sortedBlocking(blocking)
			}
			if outputExists && !publishedFinished {
				add("not_published")
			}
			add("quality_rejected")
			return disposition.CompletenessFailed, "quality_rejected", "quality gate rejected the produced revision", sortedBlocking(blocking)
		}
		if partial {
			if pub.Outcome == disposition.PubSuppressed && pub.PartialOutputPolicy == "quarantine" {
				add("producer_failed")
				add("quality_rejected")
				add("partial_output")
				add("not_published")
				return disposition.CompletenessFailed, "producer_failed", "partial output quarantine failed", sortedBlocking(blocking)
			}
			add("partial_output")
			add("producer_failed")
			return disposition.CompletenessPartial, "partial_output", "partial output retained or settled after producer failure", sortedBlocking(blocking)
		}
		add("producer_failed")
		if outputExists && !publishedFinished && pub.Outcome != disposition.PubPublished {
			add("not_published")
		}
		return disposition.CompletenessFailed, "producer_failed", "producer execution failed", sortedBlocking(blocking)
	default:
		add("producer_failed")
		return disposition.CompletenessFailed, "producer_failed", "producer terminal state is not success", sortedBlocking(blocking)
	}
}

func sortedBlocking(in []string) []string {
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

// ensureProducerDisposition links an existing immutable disposition or builds
// and persists the first terminal disposition for a job with an output
// commit. It is called before the terminal job record becomes visible and on
// recovery; a persistence failure is returned so callers fail closed.
func (d *daemon) ensureProducerDisposition(rec *jobRec) error {
	if rec == nil || !terminalJobState(rec.State) || rec.OutputCommit == "" || rec.assessmentDeferred {
		return nil
	}
	if d == nil || strings.TrimSpace(d.state) == "" {
		return nil
	}
	if !storeValidJobID(rec.ID) || !storeValidJobID(rec.OutputCommit) {
		return fmt.Errorf("producer disposition: invalid job/output identity %q/%q", rec.ID, rec.OutputCommit)
	}
	cp := cloneJobForDisposition(rec)
	finalizeJobOutcome(&cp)
	repo := cp.Pipeline
	if d.store != nil {
		if cm, err := d.store.LoadCommitByID(cp.OutputCommit); err == nil && cm != nil && cm.Repo != "" {
			repo = cm.Repo
		}
	}
	if !storeValidJobID(repo) {
		return fmt.Errorf("producer disposition: job %s repo %q is invalid", rec.ID, repo)
	}
	fileName := "job-" + rec.ID + ".json"
	if existing, _, err := d.loadJobProducerDisposition(repo, rec.OutputCommit, rec.ID); err == nil {
		if rec.DispositionID != "" && rec.DispositionID != existing.ID {
			return fmt.Errorf("%w: job %s dispositionId %q disagrees with record %q", errDispositionConflict, rec.ID, rec.DispositionID, existing.ID)
		}
		if rec.DispositionHash != "" && rec.DispositionHash != existing.RecordHash {
			return fmt.Errorf("%w: job %s dispositionHash %q disagrees with record %q", errDispositionConflict, rec.ID, rec.DispositionHash, existing.RecordHash)
		}
		if existing.Producer.JobID != rec.ID || existing.OutputCommit != rec.OutputCommit {
			return fmt.Errorf("%w: job %s disposition subject mismatch", errDispositionConflict, rec.ID)
		}
		rec.DispositionID = existing.ID
		rec.DispositionHash = existing.RecordHash
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("producer disposition for job %s is unreadable: %w", rec.ID, err)
	}
	// A job record correction that points at a different output commit is a
	// new disposition key; stale anchors from the prior commit do not prevent
	// materializing the new key. The sealed record for the old commit remains
	// immutable.
	recForBuild := cloneJobForDisposition(rec)
	finalizeJobOutcome(&recForBuild)
	if recForBuild.Manifest == nil {
		recForBuild.Manifest = d.buildJobManifest(&recForBuild)
	}
	if recForBuild.AssessmentID == "" || recForBuild.AssessmentHash == "" {
		if err := d.ensureRevisionAssessment(&recForBuild); err != nil {
			return err
		}
		rec.AssessmentID = recForBuild.AssessmentID
		rec.AssessmentHash = recForBuild.AssessmentHash
	}
	disp, err := d.buildProducerDispositionRecord(&recForBuild)
	if err != nil {
		return err
	}
	if _, err := d.saveProducerDisposition(&disp); err != nil {
		return err
	}
	rec.DispositionID = disp.ID
	rec.DispositionHash = disp.RecordHash
	_ = fileName
	return nil
}

// persistProducerDispositionForPublication writes the sealed disposition for
// a managed output publication before the revision becomes visible. publishErr
// carries an all-or-nothing upload/tombstone failure so the disposition
// matches the terminal failure the caller records after publication.
func (d *daemon) persistProducerDispositionForPublication(rec *jobRec, pl pipelineRec, commitID string, empty bool, publishErr error) error {
	if d == nil || rec == nil || commitID == "" || strings.TrimSpace(d.state) == "" {
		return nil
	}
	projected := cloneJobForDisposition(rec)
	if rec.State == stateRunning || !terminalJobState(rec.State) {
		// Success path: the job record becomes terminal after post-publish
		// work, but the revision is about to become visible now. Stamp the
		// terminal finished time once so the later terminal save preserves
		// the same durable timestamp.
		fin := rec.Finished
		if fin == "" {
			fin = now()
			rec.Finished = fin
		}
		if publishErr != nil {
			projected = projectedTerminalJob(rec, stateFailure, "upload output: "+publishErr.Error(), fin)
		} else if empty {
			projected = projectedTerminalJob(rec, stateFailure, firstNonEmpty(rec.Reason, "output publication was empty"), fin)
		} else {
			projected = projectedTerminalJob(rec, stateSuccess, rec.Reason, fin)
		}
	} else {
		projected = projectedTerminalJob(rec, rec.State, rec.Reason, rec.Finished)
	}
	projected.OutputCommit = firstNonEmpty(projected.OutputCommit, commitID)
	finalizeJobOutcome(&projected)
	// The revision identity is the open managed commit; carry its pipeline
	// repo if the job record does not name it yet.
	if projected.Pipeline == "" && pl.Pipeline.Name != "" {
		projected.Pipeline = pl.Pipeline.Name
	}
	if projected.Manifest == nil {
		projected.Manifest = d.buildJobManifest(&projected)
	}
	if err := d.ensureRevisionAssessment(&projected); err != nil {
		return err
	}
	disp, err := d.buildProducerDispositionRecord(&projected)
	if err != nil {
		return err
	}
	if _, err := d.saveProducerDisposition(&disp); err != nil {
		return err
	}
	rec.DispositionID = disp.ID
	rec.DispositionHash = disp.RecordHash
	rec.AssessmentID = projected.AssessmentID
	rec.AssessmentHash = projected.AssessmentHash
	return nil
}

// guardProducerDispositionBeforeDeletion materializes or verifies the durable
// disposition before a job directory is removed. Existing sealed records are
// never rewritten; a missing record is derived from the job record when
// possible, else synthesized as an explicit unknown tombstone.
func (d *daemon) guardProducerDispositionBeforeDeletion(rec *jobRec) error {
	if rec == nil || d == nil || strings.TrimSpace(d.state) == "" {
		return nil
	}
	return d.guardProducerDispositionForJobID(rec.ID, rec)
}

// guardProducerDispositionForJobID protects every managed output commit
// attributable to a job being deleted, including when the job record is
// corrupt or missing its outputCommit (the commit record's managedJobId is
// authoritative history). Failure to persist or verify a disposition aborts
// the deletion rather than silently dropping producer evidence.
func (d *daemon) guardProducerDispositionForJobID(id string, rec *jobRec) error {
	if d == nil || strings.TrimSpace(d.state) == "" || id == "" || !storeValidJobID(id) {
		return nil
	}
	handled := map[string]bool{}
	if rec != nil && rec.OutputCommit != "" {
		handled[rec.OutputCommit] = true
		if err := d.guardProducerDispositionForCommit(rec, rec.OutputCommit); err != nil {
			return err
		}
	}
	if d.store != nil && (rec == nil || rec.OutputCommit == "") {
		for _, cm := range d.allCommitRecs() {
			if cm == nil || cm.ManagedJobID != id || cm.ID == "" || handled[cm.ID] {
				continue
			}
			cp := &jobRec{ID: id}
			if rec != nil {
				cj := cloneJobForDisposition(rec)
				cp = &cj
			}
			cp.ID = id
			cp.OutputCommit = cm.ID
			if cp.Pipeline == "" {
				cp.Pipeline = cm.ManagedPipeline
			}
			if err := d.guardProducerDispositionForCommit(cp, cm.ID); err != nil {
				return err
			}
			handled[cm.ID] = true
		}
	}
	return nil
}

func (d *daemon) guardProducerDispositionForCommit(rec *jobRec, outputCommit string) error {
	if rec == nil || outputCommit == "" || d == nil || strings.TrimSpace(d.state) == "" {
		return nil
	}
	if rec.ID == "" || !storeValidJobID(rec.ID) || !storeValidJobID(outputCommit) {
		return fmt.Errorf("producer disposition: invalid deletion guard identity %q/%q", rec.ID, outputCommit)
	}
	var cm *store.CommitRec
	if d.store != nil {
		if loaded, err := d.store.LoadCommitByID(outputCommit); err == nil {
			cm = loaded
		}
	}
	repo := rec.Pipeline
	if cm != nil && cm.Repo != "" {
		repo = cm.Repo
	}
	if !storeValidJobID(repo) {
		return fmt.Errorf("producer disposition: job %s output commit %s has no valid repository for deletion guard", rec.ID, outputCommit)
	}
	// Preserve any existing sealed record, even when the job record itself
	// cannot be derived or is corrupt.
	if _, _, lerr := d.loadJobProducerDisposition(repo, outputCommit, rec.ID); lerr == nil {
		return nil
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return lerr
	}
	cp := cloneJobForDisposition(rec)
	cp.OutputCommit = outputCommit
	if terminalJobState(cp.State) {
		if err := d.ensureProducerDisposition(&cp); err == nil {
			if _, _, lerr := d.loadJobProducerDisposition(repo, outputCommit, cp.ID); lerr == nil {
				return nil
			}
		} else {
			// Re-check for a race with settlement/backfill writing the
			// immutable record; a corrupt existing record stays fail-closed.
			if _, _, lerr := d.loadJobProducerDisposition(repo, outputCommit, cp.ID); lerr == nil {
				return nil
			} else if !errors.Is(lerr, os.ErrNotExist) {
				return lerr
			}
		}
	}
	unknown, err := d.synthesizeUnknownDisposition(outputCommit, cp.ID, repo, cm)
	if err != nil {
		return err
	}
	if _, err := d.saveProducerDisposition(unknown); err != nil {
		return err
	}
	return nil
}

// deleteDispositionForCommit removes a disposition directory only after an
// explicit commit deletion has removed the authoritative commit record.
func (d *daemon) deleteDispositionForCommit(commitID string) {
	if d == nil || strings.TrimSpace(d.state) == "" || !storeValidJobID(commitID) {
		return
	}
	dir := dispositionCommitDir(d, commitID)
	if dir == "" {
		return
	}
	_ = os.RemoveAll(dir)
}

// deleteDispositionsForRepo removes disposition records belonging to an
// explicitly deleted repository (commits gone). Records for other repos are
// left untouched; corrupt records are preserved for diagnostics.
func (d *daemon) deleteDispositionsForRepo(repo string) {
	if d == nil || strings.TrimSpace(d.state) == "" || !storeValidJobID(repo) {
		return
	}
	root := d.dispositionsRoot()
	commits, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, ce := range commits {
		if !ce.IsDir() || strings.HasPrefix(ce.Name(), ".") {
			continue
		}
		dir := filepath.Join(root, ce.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, fe := range files {
			if fe.IsDir() || strings.HasPrefix(fe.Name(), ".") || !strings.HasSuffix(fe.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, fe.Name()))
			if err != nil {
				continue
			}
			rec, err := disposition.Decode(b)
			if err != nil || rec.Repo != repo {
				continue
			}
			_ = os.Remove(filepath.Join(dir, fe.Name()))
		}
		if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
			_ = os.Remove(dir)
		}
	}
}

// synthesizeUnknownDisposition builds a fail-closed tombstone record for a
// managed output commit whose producer evidence could not be recovered (for
// example an explicit job deletion missing a prior settlement record).
func (d *daemon) synthesizeUnknownDisposition(commitID, jobID, pipeline string, cm *store.CommitRec) (*disposition.Record, error) {
	repo := pipeline
	outputBranch := ""
	committedAt := ""
	job := jobID
	pl := pipeline
	if cm != nil {
		if cm.Repo != "" {
			repo = cm.Repo
		}
		if cm.Branch != "" {
			outputBranch = cm.Branch
		}
		committedAt = cm.CreatedAt
		if cm.ManagedJobID != "" {
			job = cm.ManagedJobID
		}
		if cm.ManagedPipeline != "" {
			pl = cm.ManagedPipeline
		}
	}
	if repo == "" {
		return nil, fmt.Errorf("producer disposition: cannot synthesize unknown disposition without repo for commit %q", commitID)
	}
	if job == "" {
		job = "unknown"
	}
	if !storeValidJobID(job) {
		return nil, fmt.Errorf("producer disposition: invalid job id %q", job)
	}
	rec := disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          repo,
		OutputCommit:  commitID,
		OutputBranch:  outputBranch,
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind:     disposition.ProducerJob,
			JobID:    job,
			Pipeline: pl,
		},
		Execution: disposition.Execution{
			State:   disposition.StateMissing,
			Outcome: "unknown",
			Datums:  disposition.Datums{},
		},
		Completeness: disposition.CompletenessUnknown,
		Reason: disposition.Reason{
			Code:    "producer_record_deleted",
			Message: "producing job record is missing and no durable terminal evidence was recorded",
		},
		BlockingReasons: []string{"producer_disposition_unknown", "producer_record_deleted"},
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
			Bindings:     []disposition.Binding{},
			InputCommits: []string{},
		},
		Digests: disposition.Digests{
			Scheme: disposition.DigestScheme,
		},
		Timestamps: disposition.Timestamps{
			CommittedAt: committedAt,
		},
		TimestampSource: "unknown",
		Source:          disposition.SourceDeletionGuard,
	}
	if cm != nil {
		rec.Digests.Commit = dispositionOptString(dispositionCommitDigestValue(cm))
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
