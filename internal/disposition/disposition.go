package disposition

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// ProducerID returns the producer identifier used in the deterministic id
// and file name for a record.
func ProducerID(kind, jobID, outputCommit string) string {
	switch kind {
	case ProducerJob, ProducerManualRun:
		return jobID
	case ProducerManualCommit:
		return outputCommit
	default:
		return jobID
	}
}

// ComputeID returns the deterministic producer disposition id:
// "pd-" plus the first 32 lowercase hex characters of
// SHA-256("sandman-producer-disposition" || NUL || repo || NUL ||
// outputCommit || NUL || producerKind || NUL || producerID).
func ComputeID(repo, outputCommit, producerKind, producerID string) string {
	h := sha256.New()
	h.Write([]byte("sandman-producer-disposition"))
	h.Write([]byte{0})
	h.Write([]byte(repo))
	h.Write([]byte{0})
	h.Write([]byte(outputCommit))
	h.Write([]byte{0})
	h.Write([]byte(producerKind))
	h.Write([]byte{0})
	h.Write([]byte(producerID))
	return "pd-" + hex.EncodeToString(h.Sum(nil))[:32]
}

// FileName returns the immutable producer filename for the record.
func (r *Record) FileName() string {
	switch r.Producer.Kind {
	case ProducerManualCommit:
		return "manual.json"
	case ProducerJob, ProducerManualRun:
		return "job-" + r.Producer.JobID + ".json"
	default:
		return r.Producer.Kind + "-" + ProducerID(r.Producer.Kind, r.Producer.JobID, r.OutputCommit) + ".json"
	}
}

// ComputeHash returns the lowercase hex SHA-256 of the canonical compact JSON
// of r with recordHash omitted and no trailing newline.
func ComputeHash(r Record) (string, error) {
	cp := r
	cp.RecordHash = ""
	cp.Normalize()
	b, err := json.Marshal(cp)
	if err != nil {
		return "", fmt.Errorf("disposition: marshal canonical document: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// CanonicalJSON returns the canonical compact JSON bytes of r (with no
// trailing newline).
func CanonicalJSON(r Record) ([]byte, error) {
	cp := r
	cp.Normalize()
	return json.Marshal(cp)
}

// Normalize fills schema/format and array defaults so arrays always serialize
// as [] rather than null.
func (r *Record) Normalize() {
	if r.SchemaVersion == 0 {
		r.SchemaVersion = SchemaVersion
	}
	if r.BlockingReasons == nil {
		r.BlockingReasons = []string{}
	}
	if r.Quality.FailedChecks == nil {
		r.Quality.FailedChecks = []string{}
	}
	if r.Inputs.Bindings == nil {
		r.Inputs.Bindings = []Binding{}
	}
	if r.Inputs.InputCommits == nil {
		r.Inputs.InputCommits = []string{}
	}
	for i := range r.Inputs.Bindings {
		if r.Inputs.Bindings[i].Path == nil {
			r.Inputs.Bindings[i].Path = []int{}
		}
	}
	if r.Digests.Scheme == "" {
		r.Digests.Scheme = DigestScheme
	}
}

// Seal assigns the deterministic id and recordHash in place.
func (r *Record) Seal() error {
	if r == nil {
		return fmt.Errorf("disposition: nil document")
	}
	r.Normalize()
	if r.Repo == "" || r.OutputCommit == "" {
		return fmt.Errorf("disposition: repo and outputCommit are required")
	}
	pid := ProducerID(r.Producer.Kind, r.Producer.JobID, r.OutputCommit)
	if pid == "" {
		return fmt.Errorf("disposition: producer identity is required")
	}
	r.ID = ComputeID(r.Repo, r.OutputCommit, r.Producer.Kind, pid)
	hash, err := ComputeHash(*r)
	if err != nil {
		return err
	}
	r.RecordHash = hash
	return nil
}

func safeSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	if s[0] == '.' {
		return false
	}
	return !strings.ContainsAny(s, "/\\")
}

func validLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Decode strictly decodes one schema-version-1 producer disposition. Unknown
// fields, trailing data, unsupported schema versions, missing required
// fields, null arrays, id/hash mismatch, and invalid enum/consistency values
// are refused explicitly.
func Decode(data []byte) (*Record, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("disposition: empty document")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, fmt.Errorf("disposition: decode: %w", err)
	}
	// Refuse an unsupported schema/format before required-field checks so a
	// newer record is always reported as unsupported (fail-closed) rather
	// than as merely malformed.
	if rawSV, ok := raw["schemaVersion"]; ok {
		var sv int
		if err := json.Unmarshal(rawSV, &sv); err == nil && sv != SchemaVersion {
			return nil, fmt.Errorf("disposition: unsupported schemaVersion %d (want %d)", sv, SchemaVersion)
		}
	}
	if rawFmt, ok := raw["format"]; ok {
		var f string
		if err := json.Unmarshal(rawFmt, &f); err == nil && f != "" && f != Format {
			return nil, fmt.Errorf("disposition: unsupported format %q", f)
		}
	}
	for _, key := range []string{
		"schemaVersion", "id", "recordHash", "format", "repo", "outputCommit",
		"ownership", "producer", "execution", "completeness", "reason",
		"blockingReasons", "publication", "quality", "inputs", "digests",
		"timestamps", "source",
	} {
		if _, ok := raw[key]; !ok {
			return nil, fmt.Errorf("disposition: missing required field %q", key)
		}
	}
	for _, key := range []string{"blockingReasons"} {
		if bytes.TrimSpace(raw[key])[0] != '[' {
			return nil, fmt.Errorf("disposition: field %q must be an array", key)
		}
	}
	var r Record
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("disposition: decode: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("disposition: unexpected trailing JSON data")
		}
		return nil, fmt.Errorf("disposition: trailing data: %w", err)
	}
	if err := Validate(&r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Validate checks a decoded/sealed record's structural and integrity
// invariants without mutating it.
func Validate(r *Record) error {
	if r == nil {
		return fmt.Errorf("disposition: nil document")
	}
	if r.SchemaVersion != SchemaVersion {
		return fmt.Errorf("disposition: unsupported schemaVersion %d (want %d)", r.SchemaVersion, SchemaVersion)
	}
	if r.Format != Format {
		return fmt.Errorf("disposition: unsupported format %q", r.Format)
	}
	if !safeSegment(r.Repo) {
		return fmt.Errorf("disposition: invalid repo %q", r.Repo)
	}
	if !safeSegment(r.OutputCommit) {
		return fmt.Errorf("disposition: invalid outputCommit %q", r.OutputCommit)
	}
	switch r.Ownership {
	case OwnershipManaged, OwnershipManual:
	default:
		return fmt.Errorf("disposition: unsupported ownership %q", r.Ownership)
	}
	switch r.Producer.Kind {
	case ProducerJob, ProducerManualRun, ProducerManualCommit:
	default:
		return fmt.Errorf("disposition: unsupported producer.kind %q", r.Producer.Kind)
	}
	pid := ProducerID(r.Producer.Kind, r.Producer.JobID, r.OutputCommit)
	if pid == "" || !safeSegment(pid) {
		return fmt.Errorf("disposition: invalid producer identity")
	}
	if (r.Producer.Kind == ProducerJob || r.Producer.Kind == ProducerManualRun) &&
		!safeSegment(r.Producer.JobID) {
		return fmt.Errorf("disposition: producer.jobId is required and must be path-safe")
	}
	if r.Producer.PipelineVersion < 0 {
		return fmt.Errorf("disposition: producer.pipelineVersion must be non-negative")
	}
	if got := ComputeID(r.Repo, r.OutputCommit, r.Producer.Kind, pid); r.ID != got {
		return fmt.Errorf("disposition: id %q does not match subject identity %q", r.ID, got)
	}
	if !validLowerHex(r.RecordHash, 64) {
		return fmt.Errorf("disposition: recordHash must be 64 lowercase hex characters")
	}
	wantHash, err := ComputeHash(*r)
	if err != nil {
		return err
	}
	if r.RecordHash != wantHash {
		return fmt.Errorf("disposition: recordHash mismatch: computed %s, recorded %s", wantHash, r.RecordHash)
	}
	switch r.Execution.State {
	case StateSuccess, StateFailure, StateKilled, StateSkipped, StateMissing, StateUnknown:
	default:
		return fmt.Errorf("disposition: unsupported execution.state %q", r.Execution.State)
	}
	switch r.Execution.Outcome {
	case "success", "partial_failure", "failure", "cancelled", "unknown":
	default:
		return fmt.Errorf("disposition: unsupported execution.outcome %q", r.Execution.Outcome)
	}
	if r.Execution.Datums.Total < 0 || r.Execution.Datums.Processed < 0 ||
		r.Execution.Datums.Recovered < 0 || r.Execution.Datums.Failed < 0 ||
		r.Execution.Datums.Skipped < 0 {
		return fmt.Errorf("disposition: datum counts must be non-negative")
	}
	switch r.Completeness {
	case CompletenessComplete, CompletenessPartial, CompletenessFailed,
		CompletenessAbandoned, CompletenessUnknown:
	default:
		return fmt.Errorf("disposition: unsupported completeness %q", r.Completeness)
	}
	if r.Reason.Code == "" {
		return fmt.Errorf("disposition: reason.code is required")
	}
	if len(r.Reason.Message) > 1024 {
		return fmt.Errorf("disposition: reason.message exceeds bound")
	}
	if r.BlockingReasons == nil {
		return fmt.Errorf("disposition: blockingReasons must be an array")
	}
	for i, code := range r.BlockingReasons {
		if code == "" {
			return fmt.Errorf("disposition: blockingReasons contains an empty code")
		}
		if i > 0 && r.BlockingReasons[i-1] >= code {
			return fmt.Errorf("disposition: blockingReasons must be sorted and unique")
		}
	}
	if r.Completeness == CompletenessComplete && len(r.BlockingReasons) > 0 {
		return fmt.Errorf("disposition: complete disposition cannot carry blocking reasons")
	}
	if r.Completeness != CompletenessComplete && len(r.BlockingReasons) == 0 {
		return fmt.Errorf("disposition: incomplete disposition requires a blocking reason")
	}
	switch r.Publication.Outcome {
	case PubPublished, PubQuarantined, PubRetained, PubSuppressed, PubNone, PubUnknown:
	default:
		return fmt.Errorf("disposition: unsupported publication.outcome %q", r.Publication.Outcome)
	}
	switch r.Publication.OutputCommitLifecycle {
	case LifecycleFinished, LifecycleAbandoned, LifecycleRetained,
		LifecycleDiscarded, LifecycleOpen, LifecycleUnknown:
	default:
		return fmt.Errorf("disposition: unsupported publication.outputCommitLifecycle %q", r.Publication.OutputCommitLifecycle)
	}
	if r.Publication.Quarantine != nil && len(r.Publication.Quarantine.Error) > 512 {
		return fmt.Errorf("disposition: quarantine error exceeds bound")
	}
	switch r.Quality.EvidenceState {
	case QualityPassed, QualityFailed, QualityAbsentPolicy, QualityUnavailable,
		QualityWrongRevision, QualityMismatchedHash, QualityUnknown:
	default:
		return fmt.Errorf("disposition: unsupported quality.evidenceState %q", r.Quality.EvidenceState)
	}
	if r.Quality.FailedChecks == nil {
		return fmt.Errorf("disposition: quality.failedChecks must be an array")
	}
	if r.Inputs.Bindings == nil || r.Inputs.InputCommits == nil {
		return fmt.Errorf("disposition: inputs arrays must not be null")
	}
	for i := range r.Inputs.Bindings {
		if r.Inputs.Bindings[i].Path == nil {
			return fmt.Errorf("disposition: input binding path must be an array")
		}
	}
	for i := 1; i < len(r.Inputs.InputCommits); i++ {
		if r.Inputs.InputCommits[i-1] > r.Inputs.InputCommits[i] {
			return fmt.Errorf("disposition: inputCommits must be sorted")
		}
		if r.Inputs.InputCommits[i-1] == r.Inputs.InputCommits[i] {
			return fmt.Errorf("disposition: inputCommits must be unique")
		}
	}
	if r.Digests.Scheme == "" {
		return fmt.Errorf("disposition: digests.scheme is required")
	}
	switch r.Source {
	case SourceSettlement, SourceBackfill, SourceDeletionGuard, SourceManual:
	default:
		return fmt.Errorf("disposition: unsupported source %q", r.Source)
	}
	if r.TimestampSource != "" && r.TimestampSource != "durable" && r.TimestampSource != "unknown" {
		return fmt.Errorf("disposition: unsupported timestampSource %q", r.TimestampSource)
	}
	if r.Timestamps.RecordedAt == "" && r.TimestampSource != "unknown" {
		return fmt.Errorf("disposition: missing recordedAt requires timestampSource unknown")
	}
	return nil
}
