package record

import (
	"cmp"

	"sandman/client"
	"sandman/internal/store"
)

// DatumState is the durable per-datum record (the dedup table).
type DatumState struct {
	Hash        string    `json:"hash"`
	Outcome     string    `json:"outcome"` // success | recovered | failed | skipped
	InputFiles  []FileRef `json:"inputFiles,omitempty"`
	Files       []FileRef `json:"files,omitempty"` // output files (path → content hash)
	Tries       int       `json:"tries,omitempty"`
	Started     string    `json:"started,omitempty"`
	Finished    string    `json:"finished,omitempty"`
	ProcessTime float64   `json:"processTime,omitempty"` // seconds
	// CPUSeconds is measured user+system CPU time for the datum's final
	// attempt when the execution backend reported it; nil is explicit
	// unknown (for example container backends without CPU accounting).
	CPUSeconds *float64 `json:"cpuSeconds,omitempty"`
	Worker     int      `json:"worker,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	// TransformHash identifies the transform that produced this record's
	// output: a skipped datum's carried files are re-run-equivalent (and
	// may concatenate with fresh output only under the same
	// transform — under a changed transform the carried content is stale
	// and a fresh datum's output for the same path supersedes it.
	TransformHash string `json:"transformHash,omitempty"`
	// Version-aware execution identity fields (cache equivalence and
	// carried replay result validation). PipelineVersion/SpecCommit/
	// ImageDigest/ExecConfigHash complete TransformHash; any mismatch means
	// a carried result is not equivalent to the execution being considered.
	PipelineVersion int    `json:"pipelineVersion,omitempty"`
	SpecCommit      string `json:"specCommit,omitempty"`
	ImageDigest     string `json:"imageDigest,omitempty"`
	ExecConfigHash  string `json:"execConfigHash,omitempty"`
	// OutputCommit is the immutable output commit of the job that owns this
	// datum result. Each Files entry's Hash is the content-addressed blob
	// reference in the store; Path is the output-relative path.
	OutputCommit string `json:"outputCommit,omitempty"`
	// CarriedFromJob/CarriedFromOutputCommit identify the original job and
	// its immutable output commit when this result was carried into a
	// failed-only replay instead of executed by this job.
	CarriedFromJob          string `json:"carriedFromJob,omitempty"`
	CarriedFromOutputCommit string `json:"carriedFromOutputCommit,omitempty"`
	// ProducerJobID is the job that actually produced this datum result.
	// The planner reads it from the cache table at execution time to record
	// the prior job identity on the next datum's cache decision; legacy
	// records without it keep the field absent.
	ProducerJobID string `json:"producerJobId,omitempty"`
	// CacheDecision is the durable cache/reuse decision observed when this
	// datum was planned for execution (reason code, source, prior evidence
	// and identity mismatch fields). It is written once with the datum
	// result; legacy records without it fall back to reconstructed history
	// marked as inferred provenance.
	CacheDecision *CacheDecision `json:"cacheDecision,omitempty"`
}

// SourceJobID returns the job identity that owns this durable datum
// result when recorded, falling back to a carried replay source job.
func (st DatumState) SourceJobID() string {
	return cmp.Or(st.ProducerJobID, st.CarriedFromJob)
}

// CacheDecision records the execution-time incremental cache decision
// for one datum. Reason and Source use the closed incremental vocabulary.
type CacheDecision struct {
	Reason               string   `json:"reason"`
	Source               string   `json:"source"`
	PreviousOutcome      string   `json:"previousOutcome,omitempty"`
	PreviousOutputCommit string   `json:"previousOutputCommit,omitempty"`
	PriorJobID           string   `json:"priorJobId,omitempty"`
	MismatchFields       []string `json:"mismatchFields,omitempty"`
}

// FileRef points at stored content: a relative path and its sha256.
type FileRef struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Size uint64 `json:"size,omitempty"`
	// Parts carries a view path's ordered content contributions when the
	// ref was built from a resolved view (union merges): the accumulated
	// content is not a stored blob, so consumers concatenate the parts
	// instead. Never persisted — refs written to records carry Hash of a
	// stored blob.
	Parts []store.ViewPart `json:"-"`
}

// ExecutionIdentity returns the identity fields recorded on a datum state.
func (st DatumState) ExecutionIdentity() client.ExecutionIdentity {
	return client.ExecutionIdentity{
		PipelineVersion:     st.PipelineVersion,
		SpecCommit:          st.SpecCommit,
		TransformHash:       st.TransformHash,
		ImageDigest:         st.ImageDigest,
		ExecutionConfigHash: st.ExecConfigHash,
	}
}

// SetExecutionIdentity stamps a datum state with an execution identity.
// TransformHash is the merge-equivalence stamp; it is preserved when
// already set by execution and filled from the identity otherwise.
func (st *DatumState) SetExecutionIdentity(id client.ExecutionIdentity) {
	st.PipelineVersion = id.PipelineVersion
	st.SpecCommit = id.SpecCommit
	st.ImageDigest = id.ImageDigest
	st.ExecConfigHash = id.ExecutionConfigHash
	if st.TransformHash == "" {
		st.TransformHash = id.TransformHash
	}
}
