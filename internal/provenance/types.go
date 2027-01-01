// Package provenance owns the durable reverse provenance index projection:
// canonical schema-version-1 entry types, the checksummed JSONL file codec,
// and the rebuildable index store. It performs only derived-state I/O: the
// authoritative commit, job, quality, manifest, artifact, pipeline-version,
// and assessment records remain the sources of truth and are read by the
// daemon's projection code.
package provenance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Index file format and version constants. A mismatch in any header value
// makes the file unusable and triggers a rebuild from authoritative records.
const (
	Format                 = "sandman.provenance.index"
	Version                = 1
	ProjectionVersion      = 1
	ClassifierRulesVersion = 1
)

// Entry schema version.
const SchemaVersion = 1

// Revision classification values (ADR 0009/0010 vocabulary).
const (
	ClassificationProductionReady = "production_ready"
	ClassificationQualityRejected = "quality_rejected"
	ClassificationExecutionFailed = "execution_failed"
	ClassificationNotPublished    = "not_published"
	ClassificationUnverified      = "unverified"
	ClassificationNoOutput        = "no_output"
	ClassificationExternal        = "external"
)

// Assessment origins.
const (
	OriginPersisted     = "persisted"
	OriginLegacyDerived = "legacy_derived"
	OriginAbsent        = "absent"
	OriginExternal      = "external"
)

// Evidence digest scheme.
const DigestScheme = "sha256-raw-v1"

// Gap codes emitted by projection and verification.
const (
	GapCommitRecordMissing         = "commit_record_missing"
	GapCommitRecordUnreadable      = "commit_record_unreadable"
	GapMissingProducerJob          = "missing_producer_job"
	GapJobRecordUnreadable         = "job_record_unreadable"
	GapManifestMissing             = "manifest_missing"
	GapQualityEvidenceUnavailable  = "quality_evidence_unavailable"
	GapArtifactManifestUnavailable = "artifact_manifest_unavailable"
	GapPipelineVersionUnavailable  = "pipeline_version_unavailable"
	GapAssessmentUnavailable       = "assessment_unavailable"
	GapProducerOutputMismatch      = "producer_output_mismatch"
	GapCommitProvenanceIncomplete  = "commit_provenance_incomplete"
)

// Entry is the deterministic value projection for one (repo, commit) key.
type Entry struct {
	SchemaVersion      int             `json:"schemaVersion"`
	Repo               string          `json:"repo"`
	Commit             string          `json:"commit"`
	CommitRecord       CommitRecord    `json:"commitRecord"`
	Producers          []Producer      `json:"producers"`
	Classification     string          `json:"classification"`
	ProductionEligible bool            `json:"productionEligible"`
	AssessmentOrigin   string          `json:"assessmentOrigin"`
	AssessmentIDs      []string        `json:"assessmentIds"`
	AssessmentHashes   []string        `json:"assessmentHashes"`
	Reasons            []Reason        `json:"reasons"`
	Complete           bool            `json:"complete"`
	Gaps               []Gap           `json:"gaps"`
	EvidenceDigests    EvidenceDigests `json:"evidenceDigests"`
	RecordHash         string          `json:"recordHash"`
}

// ProvenanceEntry is the ADR 0010 name for the keyed projection value.
type ProvenanceEntry = Entry

// ProvenanceCommit is the ADR 0010 shorthand for CommitRecord.
type ProvenanceCommit = CommitRecord

// ProvenanceProducer is the ADR 0010 shorthand for Producer.
type ProvenanceProducer = Producer

// ProvenanceGap is the ADR 0010 shorthand for Gap.
type ProvenanceGap = Gap

// ProvenanceReason is the ADR 0010 shorthand for Reason.
type ProvenanceReason = Reason

// CommitRecord is the authoritative commit metadata needed by revision
// queries.
type CommitRecord struct {
	Finished           bool     `json:"finished"`
	Empty              bool     `json:"empty"`
	Lifecycle          string   `json:"lifecycle"`
	LifecycleReason    string   `json:"lifecycleReason,omitempty"`
	LifecycleAt        string   `json:"lifecycleAt,omitempty"`
	ManagedJobID       string   `json:"managedJobId,omitempty"`
	ManagedPipeline    string   `json:"managedPipeline,omitempty"`
	Branch             string   `json:"branch,omitempty"`
	Description        string   `json:"description,omitempty"`
	CreatedAt          string   `json:"createdAt,omitempty"`
	ParentID           string   `json:"parentId,omitempty"`
	Provenance         []string `json:"provenance"`
	ProvenanceComplete bool     `json:"provenanceComplete"`
}

// Producer is one producing job/connector and its evidence summary.
type Producer struct {
	Kind                     string             `json:"kind"`
	JobID                    string             `json:"jobId"`
	Pipeline                 string             `json:"pipeline"`
	PipelineVersion          int                `json:"pipelineVersion"`
	PipelineVersionRef       string             `json:"pipelineVersionRef"`
	SpecCommit               string             `json:"specCommit"`
	State                    string             `json:"state"`
	Reason                   string             `json:"reason,omitempty"`
	Started                  string             `json:"started,omitempty"`
	Finished                 string             `json:"finished,omitempty"`
	OutputCommit             string             `json:"outputCommit"`
	ReplayOf                 string             `json:"replayOf,omitempty"`
	BackfillID               string             `json:"backfillId,omitempty"`
	PipelineVersionAvailable bool               `json:"pipelineVersionAvailable"`
	PipelineVersionDigest    *string            `json:"pipelineVersionDigest"`
	ExecutionPlanHash        string             `json:"executionPlanHash"`
	ExecutionPlanAvailable   bool               `json:"executionPlanAvailable"`
	ExecutionPlanMode        string             `json:"executionPlanMode,omitempty"`
	ExecutionIdentityKey     string             `json:"executionIdentityKey"`
	Image                    string             `json:"image,omitempty"`
	ImageDigest              *string            `json:"imageDigest"`
	ManifestID               string             `json:"manifestId"`
	ManifestAvailable        bool               `json:"manifestAvailable"`
	ManifestDigest           *string            `json:"manifestDigest"`
	Outcome                  Outcome            `json:"outcome"`
	Datums                   Datums             `json:"datums"`
	ZeroDatumCategory        string             `json:"zeroDatumCategory,omitempty"`
	Quality                  Quality            `json:"quality"`
	Assessment               Assessment         `json:"assessment"`
	SourceCommitments        []SourceCommitment `json:"sourceCommitments"`
	InputCommits             []string           `json:"inputCommits"`
	Artifacts                Artifacts          `json:"artifacts"`
	Gaps                     []Gap              `json:"gaps"`
}

// Outcome is the existing three-dimensional terminal outcome plus the
// publication policy reason and commit lifecycle.
type Outcome struct {
	Execution             string      `json:"execution"`
	DataQuality           string      `json:"dataQuality"`
	Publication           string      `json:"publication"`
	PartialOutputPolicy   string      `json:"partialOutputPolicy,omitempty"`
	PublicationReason     string      `json:"publicationReason,omitempty"`
	OutputCommitLifecycle string      `json:"outputCommitLifecycle,omitempty"`
	Quarantine            *Quarantine `json:"quarantine,omitempty"`
}

// Quarantine is the compact quarantine evidence summary.
type Quarantine struct {
	Enabled    bool   `json:"enabled"`
	Policy     string `json:"policy,omitempty"`
	Attempted  bool   `json:"attempted"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	PathPrefix string `json:"pathPrefix,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Datums records datum accounting.
type Datums struct {
	Total         int  `json:"total"`
	Processed     int  `json:"processed"`
	Recovered     int  `json:"recovered"`
	Failed        int  `json:"failed"`
	Skipped       int  `json:"skipped"`
	PartialOutput bool `json:"partialOutput"`
}

// Quality is the six-state quality evidence summary and hash anchors.
type Quality struct {
	EvidenceState            string   `json:"evidenceState"`
	Required                 bool     `json:"required"`
	Declared                 bool     `json:"declared"`
	PolicyHash               *string  `json:"policyHash"`
	ReportHash               *string  `json:"reportHash"`
	ContractOutcome          string   `json:"contractOutcome,omitempty"`
	ContractRequired         bool     `json:"contractRequired"`
	ReportAvailable          bool     `json:"reportAvailable"`
	ProtectedMirrorAvailable bool     `json:"protectedMirrorAvailable"`
	FailedChecks             []string `json:"failedChecks"`
}

// Assessment is the producer's persisted or legacy-derived assessment
// summary. No assessment is fabricated.
type Assessment struct {
	Available          bool     `json:"available"`
	Origin             string   `json:"origin"`
	ID                 string   `json:"id,omitempty"`
	AssessmentHash     string   `json:"assessmentHash,omitempty"`
	RulesVersion       int      `json:"rulesVersion"`
	Classification     string   `json:"classification,omitempty"`
	ProductionEligible bool     `json:"productionEligible"`
	Reasons            []Reason `json:"reasons"`
}

// SourceCommitment is one frozen input binding (or connector manifest
// commitment).
type SourceCommitment struct {
	Kind                   string `json:"kind"`
	Path                   []int  `json:"path,omitempty"`
	Key                    string `json:"key,omitempty"`
	Name                   string `json:"name,omitempty"`
	Repo                   string `json:"repo,omitempty"`
	Branch                 string `json:"branch,omitempty"`
	Commit                 string `json:"commit,omitempty"`
	Connector              string `json:"connector,omitempty"`
	Version                string `json:"version,omitempty"`
	SpecHash               string `json:"specHash,omitempty"`
	SourceIdentityHash     string `json:"sourceIdentityHash,omitempty"`
	RunID                  string `json:"runId,omitempty"`
	ManifestDigest         string `json:"manifestDigest,omitempty"`
	BeforeCheckpointDigest string `json:"beforeCheckpointDigest,omitempty"`
	AfterCheckpointDigest  string `json:"afterCheckpointDigest,omitempty"`
}

// Artifacts references the authoritative job artifact manifest.
type Artifacts struct {
	ManifestAvailable bool    `json:"manifestAvailable"`
	ManifestDigest    *string `json:"manifestDigest"`
	Count             int     `json:"count"`
}

// Gap is one explicit missing/unreadable evidence item.
type Gap struct {
	Code    string `json:"code"`
	Subject string `json:"subject"`
	Message string `json:"message"`
}

// Reason is one structured classification/eligibility reason.
type Reason struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// EvidenceDigests binds the projection to authoritative record bytes and
// intrinsic contract hashes.
type EvidenceDigests struct {
	Scheme    string           `json:"scheme"`
	Commit    *string          `json:"commit"`
	Producers []ProducerDigest `json:"producers"`
}

// ProducerDigest holds per-producer evidence anchors.
type ProducerDigest struct {
	Subject          string  `json:"subject"`
	Job              *string `json:"job"`
	Manifest         *string `json:"manifest"`
	QualityReport    *string `json:"qualityReport"`
	Assessment       *string `json:"assessment"`
	ArtifactManifest *string `json:"artifactManifest"`
	PipelineVersion  *string `json:"pipelineVersion"`
	Commit           *string `json:"commit"`
}

// Key returns the canonical index key for a revision.
func Key(repo, commit string) string { return repo + "/" + commit }

// ParseKey splits a canonical key into repo and commit.
func ParseKey(key string) (string, string, error) {
	i := strings.LastIndexByte(key, '/')
	if i <= 0 || i == len(key)-1 {
		return "", "", fmt.Errorf("invalid provenance key %q", key)
	}
	repo, commit := key[:i], key[i+1:]
	if !ValidRepo(repo) || !ValidCommit(commit) {
		return "", "", fmt.Errorf("invalid provenance key %q", key)
	}
	return repo, commit, nil
}

// ValidCommit reports whether id is a 16-lowercase-hex commit id.
func ValidCommit(id string) bool {
	if len(id) != 16 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ValidRepo reports whether name is a syntactically usable repository name.
// Path separators, traversal names, and control characters are rejected.
func ValidRepo(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == 0 || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func uniqueSortedStrings(in []string) []string {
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

// NormalizeGaps canonicalizes gap ordering and removes duplicates, returning
// a new slice without mutating in. Gaps are sorted by (code, subject,
// message); gaps without a code are dropped, and duplicates sharing a
// (code, subject) keep the lexicographically first message. The result is
// never nil.
func NormalizeGaps(in []Gap) []Gap {
	if len(in) == 0 {
		return []Gap{}
	}
	cp := append([]Gap(nil), in...)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].Code != cp[j].Code {
			return cp[i].Code < cp[j].Code
		}
		if cp[i].Subject != cp[j].Subject {
			return cp[i].Subject < cp[j].Subject
		}
		return cp[i].Message < cp[j].Message
	})
	out := make([]Gap, 0, len(cp))
	seen := map[string]bool{}
	for _, g := range cp {
		if g.Code == "" {
			continue
		}
		key := g.Code + "\x00" + g.Subject
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, g)
	}
	return out
}

func normalizeReasons(in []Reason) []Reason {
	if len(in) == 0 {
		return []Reason{}
	}
	cp := append([]Reason(nil), in...)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].Code != cp[j].Code {
			return cp[i].Code < cp[j].Code
		}
		return cp[i].Message < cp[j].Message
	})
	out := make([]Reason, 0, len(cp))
	seen := map[string]bool{}
	for _, r := range cp {
		if r.Code == "" {
			continue
		}
		k := r.Code + "\x00" + r.Message
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
	}
	return out
}

// Normalize canonicalizes ordering and ensures every array is explicitly
// empty rather than nil. Source commitments retain declaration order.
func (e *Entry) Normalize() {
	if e.SchemaVersion == 0 {
		e.SchemaVersion = SchemaVersion
	}
	e.CommitRecord.Provenance = uniqueSortedStrings(e.CommitRecord.Provenance)
	if e.Producers == nil {
		e.Producers = []Producer{}
	}
	for i := range e.Producers {
		p := &e.Producers[i]
		if p.Kind == "" {
			p.Kind = "job"
		}
		p.InputCommits = uniqueSortedStrings(p.InputCommits)
		if p.SourceCommitments == nil {
			p.SourceCommitments = []SourceCommitment{}
		}
		p.Gaps = NormalizeGaps(p.Gaps)
		if p.Quality.FailedChecks == nil {
			p.Quality.FailedChecks = []string{}
		}
		sort.Strings(p.Quality.FailedChecks)
		p.Quality.FailedChecks = compactStrings(p.Quality.FailedChecks)
		if p.Assessment.Reasons == nil {
			p.Assessment.Reasons = []Reason{}
		}
		p.Assessment.Reasons = normalizeReasons(p.Assessment.Reasons)
	}
	sort.SliceStable(e.Producers, func(i, j int) bool {
		a, b := e.Producers[i], e.Producers[j]
		if a.JobID != b.JobID {
			return a.JobID < b.JobID
		}
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		return a.Kind < b.Kind
	})
	if e.AssessmentIDs == nil {
		e.AssessmentIDs = []string{}
	}
	if e.AssessmentHashes == nil {
		e.AssessmentHashes = []string{}
	}
	e.Reasons = normalizeReasons(e.Reasons)
	if e.Gaps == nil {
		e.Gaps = []Gap{}
	}
	e.Gaps = NormalizeGaps(e.Gaps)
	if e.EvidenceDigests.Producers == nil {
		e.EvidenceDigests.Producers = []ProducerDigest{}
	}
	sort.SliceStable(e.EvidenceDigests.Producers, func(i, j int) bool {
		return e.EvidenceDigests.Producers[i].Subject < e.EvidenceDigests.Producers[j].Subject
	})
}

func compactStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := in[:0]
	prev := ""
	for i, s := range in {
		if i > 0 && s == prev {
			continue
		}
		out = append(out, s)
		prev = s
	}
	return out
}

// ComputeRecordHash hashes the canonical compact JSON of e with recordHash
// omitted.
func (e Entry) ComputeRecordHash() (string, error) {
	e.Normalize()
	e.RecordHash = ""
	b, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Seal normalizes e and stamps its deterministic recordHash.
func (e *Entry) Seal() error {
	e.Normalize()
	h, err := e.ComputeRecordHash()
	if err != nil {
		return err
	}
	e.RecordHash = h
	return nil
}

// Validate checks the entry identity, schema, arrays, and record hash.
func (e Entry) Validate() error {
	if e.SchemaVersion != SchemaVersion {
		return fmt.Errorf("provenance entry: unsupported schemaVersion %d", e.SchemaVersion)
	}
	if !ValidRepo(e.Repo) {
		return fmt.Errorf("provenance entry: invalid repo %q", e.Repo)
	}
	if !ValidCommit(e.Commit) {
		return fmt.Errorf("provenance entry: invalid commit %q", e.Commit)
	}
	if e.Classification == "" {
		return fmt.Errorf("provenance entry: classification is required")
	}
	if e.RecordHash == "" || len(e.RecordHash) != 64 {
		return fmt.Errorf("provenance entry: invalid recordHash %q", e.RecordHash)
	}
	for i := range len(e.RecordHash) {
		c := e.RecordHash[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return fmt.Errorf("provenance entry: recordHash must be lowercase hex")
		}
	}
	if e.CommitRecord.Provenance == nil || e.Producers == nil ||
		e.AssessmentIDs == nil || e.AssessmentHashes == nil ||
		e.Reasons == nil || e.Gaps == nil ||
		e.EvidenceDigests.Producers == nil {
		return fmt.Errorf("provenance entry: arrays must not be null")
	}
	if e.EvidenceDigests.Scheme != DigestScheme {
		return fmt.Errorf("provenance entry: unsupported digest scheme %q", e.EvidenceDigests.Scheme)
	}
	for _, p := range e.Producers {
		if p.SourceCommitments == nil || p.InputCommits == nil ||
			p.Quality.FailedChecks == nil || p.Assessment.Reasons == nil || p.Gaps == nil {
			return fmt.Errorf("provenance entry: producer arrays must not be null")
		}
	}
	want, err := e.ComputeRecordHash()
	if err != nil {
		return err
	}
	if want != e.RecordHash {
		return fmt.Errorf("provenance entry: recordHash mismatch (computed %s, recorded %s)", want, e.RecordHash)
	}
	return nil
}

// NewEntry returns an initialized empty-producer entry for key.
func NewEntry(repo, commit string) Entry {
	return Entry{
		SchemaVersion:    SchemaVersion,
		Repo:             repo,
		Commit:           commit,
		CommitRecord:     CommitRecord{Provenance: []string{}},
		Producers:        []Producer{},
		Classification:   ClassificationExternal,
		AssessmentOrigin: OriginExternal,
		AssessmentIDs:    []string{},
		AssessmentHashes: []string{},
		Reasons:          []Reason{},
		Gaps:             []Gap{},
		EvidenceDigests: EvidenceDigests{
			Scheme:    DigestScheme,
			Producers: []ProducerDigest{},
		},
	}
}

// StringPtr returns a pointer to s, or nil when s is empty.
func StringPtr(s string) *string { return strPtr(s) }
