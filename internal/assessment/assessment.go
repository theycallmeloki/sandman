package assessment

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

// ComputeID returns the deterministic assessment id for a subject pair:
// "ra-" plus the first 32 lowercase hex characters of
// SHA-256("sandman-revision-assessment" || NUL || repo || NUL || jobId).
func ComputeID(repo, jobID string) string {
	h := sha256.New()
	h.Write([]byte("sandman-revision-assessment"))
	h.Write([]byte{0})
	h.Write([]byte(repo))
	h.Write([]byte{0})
	h.Write([]byte(jobID))
	return "ra-" + hex.EncodeToString(h.Sum(nil))[:32]
}

// ComputeHash returns the lowercase hex SHA-256 of the canonical compact JSON
// of a with assessmentHash omitted and no trailing newline.
func ComputeHash(a Assessment) (string, error) {
	cp := a
	cp.AssessmentHash = ""
	cp.Normalize()
	b, err := json.Marshal(cp)
	if err != nil {
		return "", fmt.Errorf("assessment: marshal canonical document: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// CanonicalJSON returns the canonical compact JSON bytes of a (with no
// trailing newline). For a sealed document this is the persisted form.
func CanonicalJSON(a Assessment) ([]byte, error) {
	cp := a
	cp.Normalize()
	return json.Marshal(cp)
}

// Normalize fills schema/rules versions and array defaults so arrays always
// serialize as [] rather than null.
func (a *Assessment) Normalize() {
	if a.SchemaVersion == 0 {
		a.SchemaVersion = SchemaVersion
	}
	if a.RulesVersion == 0 {
		a.RulesVersion = RulesVersion
	}
	if a.Reasons == nil {
		a.Reasons = []Reason{}
	}
	if a.Warnings == nil {
		a.Warnings = []Warning{}
	}
	if a.Quality.FailedChecks == nil {
		a.Quality.FailedChecks = []string{}
	}
	if a.Provenance.InputBindings == nil {
		a.Provenance.InputBindings = []InputBinding{}
	}
	if a.Provenance.InputCommits == nil {
		a.Provenance.InputCommits = []string{}
	}
	if a.Provenance.CommitProvenance == nil {
		a.Provenance.CommitProvenance = []string{}
	}
	if a.Evidence.Gaps == nil {
		a.Evidence.Gaps = []Gap{}
	}
}

// SetClassificationHints records builder-only commit disposition facts used
// by Classify. The hints are never serialized.
func (a *Assessment) SetClassificationHints(commitMissing, commitOpen, commitEmpty bool) {
	if a == nil {
		return
	}
	a.commitMissing = commitMissing
	a.commitOpen = commitOpen
	a.commitEmpty = commitEmpty
}

// Seal assigns the deterministic id and assessmentHash in place.
func (a *Assessment) Seal() error {
	if a == nil {
		return fmt.Errorf("assessment: nil document")
	}
	a.Normalize()
	if a.Subject.Repo == "" || a.Subject.JobID == "" {
		return fmt.Errorf("assessment: subject repo and jobId are required")
	}
	a.ID = ComputeID(a.Subject.Repo, a.Subject.JobID)
	hash, err := ComputeHash(*a)
	if err != nil {
		return err
	}
	a.AssessmentHash = hash
	return nil
}

type stringSet map[string]bool

func (s stringSet) add(code, message string) bool {
	key := code + "\x00" + message
	if s[key] {
		return false
	}
	s[key] = true
	return true
}

// Classify computes the closed classification, productionEligible flag,
// structured reasons, and warnings from the document's evidence fields. It
// is pure and deterministic: it reads no wall clock and no external state.
func Classify(a *Assessment) {
	if a == nil {
		return
	}
	a.Normalize()
	a.Reasons = []Reason{}
	a.Warnings = []Warning{}
	seenReasons := stringSet{}
	seenWarnings := stringSet{}

	hasCode := func(code string) bool {
		for _, r := range a.Reasons {
			if r.Code == code {
				return true
			}
		}
		return false
	}
	addBlocking := func(code, message string) {
		if code == "" {
			return
		}
		if seenReasons.add(code, message) {
			a.Reasons = append(a.Reasons, Reason{Code: code, Blocking: true, Message: message})
		}
	}
	addBlockingOnce := func(code, message string) {
		if hasCode(code) {
			return
		}
		addBlocking(code, message)
	}
	addWarning := func(code, message string) {
		if code == "" {
			return
		}
		if seenWarnings.add(code, message) {
			a.Warnings = append(a.Warnings, Warning{Code: code, Message: message})
		}
	}

	// Evidence gaps are all blocking unverified conditions.
	a.Evidence.Complete = len(a.Evidence.Gaps) == 0
	for _, gap := range a.Evidence.Gaps {
		addBlocking(gap.Code, gap.Message)
	}

	qualityRejected := false
	switch a.Quality.EvidenceState {
	case QualityFailed:
		qualityRejected = true
	case QualityAbsentPolicy:
		addWarning(WarningQualityPolicyAbsent, "no quality policy was declared; quality evidence is not required")
	case QualityUnavailable, QualityWrongRevision, QualityMismatchedHash:
		// The builder records the corresponding evidence gap; keep the
		// unverified precedence even if a caller did not populate gaps.
		switch a.Quality.EvidenceState {
		case QualityUnavailable:
			addBlockingOnce(ReasonQualityEvidenceUnavailable, "required quality evidence is unavailable")
		case QualityWrongRevision:
			addBlockingOnce(ReasonQualityWrongRevision, "quality evidence belongs to a different revision or execution identity")
		case QualityMismatchedHash:
			addBlockingOnce(ReasonQualityMismatchedHash, "quality evidence integrity mismatch")
		}
		a.Evidence.Complete = false
	case QualityPassed:
	default:
		if a.Quality.Declared || a.Quality.Required {
			addBlockingOnce(ReasonQualityEvidenceUnavailable, "quality evidence state is unknown")
			a.Evidence.Complete = false
		}
	}
	if a.Quality.State != nil && a.Quality.EvidenceState != QualityUnavailable &&
		a.Quality.EvidenceState != QualityWrongRevision && a.Quality.EvidenceState != QualityMismatchedHash {
		switch *a.Quality.State {
		case "failed", "quarantined", "quarantine_failed":
			qualityRejected = true
		}
	}
	if qualityRejected {
		addBlocking(ReasonQualityRejected, "quality gate failed")
	}

	executionFailed := false
	switch a.Execution.State {
	case ExecutionSuccess:
	case ExecutionFailure:
		executionFailed = true
		addBlocking(ReasonProducerFailed, boundedMessage(a.Execution.Reason, "producer execution failed"))
	case ExecutionKilled:
		executionFailed = true
		addBlocking(ReasonProducerKilled, boundedMessage(a.Execution.Reason, "producer execution was killed"))
	case ExecutionSkipped:
		executionFailed = true
		addBlocking(ReasonProducerSkipped, boundedMessage(a.Execution.Reason, "producer execution was skipped"))
	default:
		executionFailed = true
		addBlocking(ReasonProducerFailed, "producer terminal state is not success")
	}
	if a.Execution.Outcome != "" && a.Execution.Outcome != OutcomeSuccess {
		executionFailed = true
		// A state-specific failure (failure/killed/skipped) already records
		// its own producer reason; the generic outcome reason is only needed
		// when the terminal state itself claimed success.
		if !a.Datums.PartialOutput && a.Execution.State == ExecutionSuccess {
			addBlockingOnce(ReasonProducerFailed, "execution outcome is not success")
		}
	}
	if a.Datums.PartialOutput {
		executionFailed = true
		addBlocking(ReasonPartialOutput, "partial output revision")
	}

	noOutput := a.Execution.State == ExecutionSuccess &&
		(a.Execution.Outcome == "" || a.Execution.Outcome == OutcomeSuccess) &&
		!a.Datums.PartialOutput && a.Subject.OutputCommit == ""
	if noOutput {
		addBlocking(ReasonNoOutputCommit, "terminal success produced no output revision")
		if a.Execution.ZeroDatumCategory != "" {
			addBlocking(ReasonZeroDatumEmpty, "zero-datum execution produced no output revision")
		}
	}

	publishedOK := false
	if a.Subject.OutputCommit != "" {
		outcome := a.Publication.Outcome
		lifecycle := ""
		if a.Publication.OutputCommitLifecycle != nil {
			lifecycle = *a.Publication.OutputCommitLifecycle
		}
		publishedOK = outcome == "published" && lifecycle == LifecycleFinished && !a.commitMissing && !a.commitOpen
		if !publishedOK {
			if a.commitMissing {
				addBlocking(ReasonOutputCommitUnpublished, "output commit is absent from the output repository")
			}
			if a.commitOpen || lifecycle == "" || (lifecycle != LifecycleFinished && lifecycle != LifecycleAbandon && lifecycle != LifecycleRetain && lifecycle != LifecycleDiscard) {
				addBlocking(ReasonOutputCommitUnfinished, "output commit is not finished and published")
			}
			if outcome != "published" {
				addBlocking(ReasonNotPublished, "output revision was not published")
			}
			if !a.commitMissing && outcome == "published" && lifecycle != LifecycleFinished {
				addBlocking(ReasonNotPublished, "output revision did not resolve to a finished published commit")
			}
		}
	}

	if a.Subject.OutputCommit != "" && a.commitEmpty {
		addWarning(WarningEmptyOutputCommit, "published revision is an explicitly empty commit")
	}

	hasUnverified := !a.Evidence.Complete
	if hasUnverified {
		if len(a.Reasons) == 0 {
			addBlocking(ReasonEvidenceDigestMismatch, "required evidence is incomplete or does not match")
		}
	}

	switch {
	case hasUnverified:
		a.Classification = ClassificationUnverified
	case qualityRejected:
		a.Classification = ClassificationQualityRejected
	case executionFailed:
		a.Classification = ClassificationExecutionFailed
	case noOutput:
		a.Classification = ClassificationNoOutput
	case !publishedOK:
		a.Classification = ClassificationNotPublished
	default:
		if a.Quality.EvidenceState != QualityPassed && a.Quality.EvidenceState != QualityAbsentPolicy {
			addBlockingOnce(ReasonQualityEvidenceUnavailable, "quality evidence is required and not verified")
			a.Classification = ClassificationUnverified
		} else {
			a.Classification = ClassificationProductionReady
		}
	}

	// Guarantee every non-ready classification carries a blocking reason.
	hasBlocking := false
	for _, r := range a.Reasons {
		if r.Blocking {
			hasBlocking = true
			break
		}
	}
	if a.Classification != ClassificationProductionReady && !hasBlocking {
		code := ReasonEvidenceDigestMismatch
		msg := "revision is not production eligible"
		switch a.Classification {
		case ClassificationQualityRejected:
			code, msg = ReasonQualityRejected, "quality gate failed"
		case ClassificationExecutionFailed:
			code, msg = ReasonProducerFailed, "producer execution failed"
		case ClassificationNoOutput:
			code, msg = ReasonNoOutputCommit, "terminal success produced no output revision"
		case ClassificationNotPublished:
			code, msg = ReasonNotPublished, "output revision was not published"
		}
		addBlocking(code, msg)
	}

	sort.Slice(a.Reasons, func(i, j int) bool {
		if a.Reasons[i].Code != a.Reasons[j].Code {
			return a.Reasons[i].Code < a.Reasons[j].Code
		}
		return a.Reasons[i].Message < a.Reasons[j].Message
	})
	sort.Slice(a.Warnings, func(i, j int) bool {
		if a.Warnings[i].Code != a.Warnings[j].Code {
			return a.Warnings[i].Code < a.Warnings[j].Code
		}
		return a.Warnings[i].Message < a.Warnings[j].Message
	})
	a.ProductionEligible = a.Classification == ClassificationProductionReady && !hasBlockingReason(a.Reasons)
}

func hasBlockingReason(reasons []Reason) bool {
	for _, r := range reasons {
		if r.Blocking {
			return true
		}
	}
	return false
}

func boundedMessage(reason, fallback string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fallback
	}
	const max = 1024
	if len(reason) > max {
		reason = reason[:max]
	}
	return reason
}

// Decode strictly decodes one schema-version-1 assessment document. Unknown
// fields, trailing data, unsupported schema/rules versions, missing required
// top-level fields, null arrays, id/hash mismatch, and classification/
// eligibility inconsistencies are refused explicitly.
func Decode(data []byte) (*Assessment, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("assessment: empty document")
	}
	// Required top-level keys and array nullability are checked before the
	// struct decode so omitted fields cannot masquerade as valid zero values.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, fmt.Errorf("assessment: decode: %w", err)
	}
	for _, key := range []string{
		"schemaVersion", "id", "assessmentHash", "rulesVersion", "assessedAt",
		"subject", "execution", "datums", "quality", "provenance",
		"publicationPolicy", "publication", "evidence", "classification",
		"productionEligible", "reasons", "warnings",
	} {
		if _, ok := raw[key]; !ok {
			return nil, fmt.Errorf("assessment: missing required field %q", key)
		}
	}
	for _, key := range []string{"reasons", "warnings"} {
		if bytes.TrimSpace(raw[key])[0] != '[' {
			return nil, fmt.Errorf("assessment: field %q must be an array", key)
		}
	}
	var a Assessment
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("assessment: decode: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("assessment: unexpected trailing JSON data")
		}
		return nil, fmt.Errorf("assessment: trailing data: %w", err)
	}
	if err := Validate(&a); err != nil {
		return nil, err
	}
	return &a, nil
}

// Validate checks a decoded/sealed assessment's structural and integrity
// invariants without mutating it.
func Validate(a *Assessment) error {
	if a == nil {
		return fmt.Errorf("assessment: nil document")
	}
	if a.SchemaVersion != SchemaVersion {
		return fmt.Errorf("assessment: unsupported schemaVersion %d (want %d)", a.SchemaVersion, SchemaVersion)
	}
	if a.RulesVersion != RulesVersion {
		return fmt.Errorf("assessment: unsupported rulesVersion %d (want %d)", a.RulesVersion, RulesVersion)
	}
	if a.Subject.Repo == "" || a.Subject.JobID == "" {
		return fmt.Errorf("assessment: subject repo and jobId are required")
	}
	if a.Subject.PipelineVersion < 1 {
		return fmt.Errorf("assessment: subject pipelineVersion must be positive")
	}
	if got := ComputeID(a.Subject.Repo, a.Subject.JobID); a.ID != got {
		return fmt.Errorf("assessment: id %q does not match subject identity %q", a.ID, got)
	}
	if len(a.AssessmentHash) != 64 {
		return fmt.Errorf("assessment: assessmentHash must be 64 lowercase hex characters")
	}
	for _, c := range a.AssessmentHash {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return fmt.Errorf("assessment: assessmentHash must be lowercase hex")
		}
	}
	wantHash, err := ComputeHash(*a)
	if err != nil {
		return err
	}
	if a.AssessmentHash != wantHash {
		return fmt.Errorf("assessment: assessmentHash mismatch: computed %s, recorded %s", wantHash, a.AssessmentHash)
	}
	if a.Reasons == nil || a.Warnings == nil {
		return fmt.Errorf("assessment: reasons and warnings arrays are required")
	}
	if a.Quality.FailedChecks == nil || a.Evidence.Gaps == nil ||
		a.Provenance.InputBindings == nil || a.Provenance.InputCommits == nil ||
		a.Provenance.CommitProvenance == nil {
		return fmt.Errorf("assessment: arrays must not be null")
	}
	if !a.Evidence.Complete && len(a.Evidence.Gaps) == 0 {
		return fmt.Errorf("assessment: incomplete evidence requires explicit gaps")
	}
	if a.Evidence.Complete && len(a.Evidence.Gaps) > 0 {
		return fmt.Errorf("assessment: complete evidence cannot carry gaps")
	}
	for i := 1; i < len(a.Reasons); i++ {
		prev, cur := a.Reasons[i-1], a.Reasons[i]
		if prev.Code > cur.Code || (prev.Code == cur.Code && prev.Message > cur.Message) {
			return fmt.Errorf("assessment: reasons are not sorted by (code, message)")
		}
		if prev.Code == cur.Code && prev.Message == cur.Message && prev.Blocking == cur.Blocking {
			return fmt.Errorf("assessment: duplicate reason %q", cur.Code)
		}
	}
	for i := 1; i < len(a.Warnings); i++ {
		prev, cur := a.Warnings[i-1], a.Warnings[i]
		if prev.Code > cur.Code || (prev.Code == cur.Code && prev.Message > cur.Message) {
			return fmt.Errorf("assessment: warnings are not sorted by (code, message)")
		}
	}
	switch a.Classification {
	case ClassificationProductionReady, ClassificationQualityRejected,
		ClassificationExecutionFailed, ClassificationNotPublished,
		ClassificationUnverified, ClassificationNoOutput:
	default:
		return fmt.Errorf("assessment: unsupported classification %q", a.Classification)
	}
	switch a.Execution.State {
	case ExecutionSuccess, ExecutionFailure, ExecutionKilled, ExecutionSkipped:
	default:
		return fmt.Errorf("assessment: unsupported execution.state %q", a.Execution.State)
	}
	switch a.Execution.Outcome {
	case OutcomeSuccess, OutcomePartial, OutcomeFailure, OutcomeCancelled:
	default:
		return fmt.Errorf("assessment: unsupported execution.outcome %q", a.Execution.Outcome)
	}
	if a.Datums.Total < 0 || a.Datums.Processed < 0 || a.Datums.Recovered < 0 ||
		a.Datums.Failed < 0 || a.Datums.Skipped < 0 || a.Datums.Retried < 0 || a.Datums.MaxTries < 0 {
		return fmt.Errorf("assessment: datum counts must be non-negative")
	}
	switch a.Quality.EvidenceState {
	case QualityAbsentPolicy, QualityPassed, QualityFailed, QualityUnavailable,
		QualityWrongRevision, QualityMismatchedHash:
	default:
		return fmt.Errorf("assessment: unsupported quality.evidenceState %q", a.Quality.EvidenceState)
	}
	switch a.Publication.Outcome {
	case "published", "quarantined", "retained", "suppressed", "not_applicable":
	default:
		return fmt.Errorf("assessment: unsupported publication.outcome %q", a.Publication.Outcome)
	}
	if a.Publication.OutputCommitLifecycle != nil {
		switch *a.Publication.OutputCommitLifecycle {
		case LifecycleFinished, LifecycleAbandon, LifecycleRetain, LifecycleDiscard:
		default:
			return fmt.Errorf("assessment: unsupported publication.outputCommitLifecycle %q", *a.Publication.OutputCommitLifecycle)
		}
	}
	if strings.TrimSpace(a.Subject.Pipeline) == "" || a.Subject.JobID == "" {
		return fmt.Errorf("assessment: subject identity is incomplete")
	}
	for _, r := range a.Reasons {
		if r.Code == "" {
			return fmt.Errorf("assessment: reason code is required")
		}
	}
	for _, w := range a.Warnings {
		if w.Code == "" {
			return fmt.Errorf("assessment: warning code is required")
		}
	}
	blocking := hasBlockingReason(a.Reasons)
	if a.Classification == ClassificationProductionReady && blocking {
		return fmt.Errorf("assessment: production_ready cannot carry blocking reasons")
	}
	if a.Classification != ClassificationProductionReady && !blocking {
		return fmt.Errorf("assessment: non-ready classification %q requires a blocking reason", a.Classification)
	}
	if a.ProductionEligible != (a.Classification == ClassificationProductionReady && !blocking) {
		return fmt.Errorf("assessment: productionEligible disagrees with classification/reasons")
	}
	return nil
}
