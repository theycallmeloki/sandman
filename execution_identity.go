package main

// Execution identity and historical cache equivalence.
//
// Live pipeline dedup remains content-based (a pipeline update does not
// reprocess unchanged live datums). Replay/backfill cache entries and
// carried failed-only results are equivalence-checked against a full
// execution identity: pipeline version, specification commit, transform
// identity, immutable image digest, and the relevant execution
// configuration. Any component mismatch is a cache miss (and a carried
// result with a mismatched identity is rejected).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"sandman/client"
)

// executionConfigIdentity is the canonical "relevant execution
// configuration" component of an execution identity. The transform hash is
// included because transform fields (cmd, env, resources, timeouts,
// secrets, customization) govern the produced output; pipeline execution
// shape fields are included so a changed execution configuration never
// reuses a prior cache entry.
type executionConfigIdentity struct {
	TransformHash          string            `json:"transformHash"`
	Parallelism            int               `json:"parallelism,omitempty"`
	ParallelismCoefficient float64           `json:"parallelismCoefficient,omitempty"`
	Autoscaling            bool              `json:"autoscaling,omitempty"`
	MaxQueueSize           int               `json:"maxQueueSize,omitempty"`
	ChunkSpec              *client.ChunkSpec `json:"chunkSpec,omitempty"`
	Placement              string            `json:"placement,omitempty"`
}

// executionConfigHash digests the relevant execution configuration of a
// pipeline/transform pair.
func executionConfigHash(pl pipelineRec, tr *client.Transform) string {
	cfg := executionConfigIdentity{
		TransformHash: transformHash(tr),
		Autoscaling:   pl.Pipeline.Autoscaling,
		MaxQueueSize:  pl.Pipeline.MaxQueueSize,
		ChunkSpec:     pl.Pipeline.ChunkSpec,
		Placement:     pl.Pipeline.Placement,
	}
	if pl.Pipeline.Parallelism != nil {
		cfg.Parallelism = pl.Pipeline.Parallelism.Constant
		cfg.ParallelismCoefficient = pl.Pipeline.Parallelism.Coefficient
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// computeJobExecutionIdentity derives the execution identity from a job
// record and its pipeline snapshot. A stored identity (for example on a
// replay job, whose Transform.Image is pinned) is authoritative once
// present; missing digest/version fields are filled from the record.
func computeJobExecutionIdentity(pl pipelineRec, rec *jobRec) client.ExecutionIdentity {
	if rec != nil && rec.ExecutionIdentity != nil {
		id := *rec.ExecutionIdentity
		if id.PipelineVersion == 0 {
			id.PipelineVersion = rec.Version
			if id.PipelineVersion == 0 {
				id.PipelineVersion = pl.Version
			}
		}
		if id.SpecCommit == "" {
			id.SpecCommit = rec.SpecCommit
			if id.SpecCommit == "" {
				id.SpecCommit = pl.SpecCommit
			}
		}
		if id.ImageDigest == "" && rec.ImageDigest != nil {
			id.ImageDigest = strings.TrimSpace(*rec.ImageDigest)
		}
		if id.TransformHash == "" || id.ExecutionConfigHash == "" {
			tr := rec.Transform
			if tr == nil {
				tr = pl.Pipeline.Transform
			}
			if id.TransformHash == "" {
				id.TransformHash = transformHash(tr)
			}
			if id.ExecutionConfigHash == "" {
				id.ExecutionConfigHash = executionConfigHash(pl, tr)
			}
		}
		return id
	}
	var id client.ExecutionIdentity
	if rec != nil {
		id.PipelineVersion = rec.Version
		id.SpecCommit = rec.SpecCommit
		if rec.ImageDigest != nil {
			id.ImageDigest = strings.TrimSpace(*rec.ImageDigest)
		}
	}
	if id.PipelineVersion == 0 {
		id.PipelineVersion = pl.Version
	}
	if id.SpecCommit == "" {
		id.SpecCommit = pl.SpecCommit
	}
	var tr *client.Transform
	if rec != nil {
		tr = rec.Transform
	}
	if tr == nil {
		tr = pl.Pipeline.Transform
	}
	id.TransformHash = transformHash(tr)
	id.ExecutionConfigHash = executionConfigHash(pl, tr)
	return id
}

// executionIdentity returns the identity fields recorded on a datum state.
func (st datumState) executionIdentity() client.ExecutionIdentity {
	return client.ExecutionIdentity{
		PipelineVersion:     st.PipelineVersion,
		SpecCommit:          st.SpecCommit,
		TransformHash:       st.TransformHash,
		ImageDigest:         st.ImageDigest,
		ExecutionConfigHash: st.ExecConfigHash,
	}
}

// setExecutionIdentity stamps a datum state with an execution identity.
// TransformHash is the merge-equivalence stamp; it is preserved when
// already set by execution and filled from the identity otherwise.
func (st *datumState) setExecutionIdentity(id client.ExecutionIdentity) {
	st.PipelineVersion = id.PipelineVersion
	st.SpecCommit = id.SpecCommit
	st.ImageDigest = id.ImageDigest
	st.ExecConfigHash = id.ExecutionConfigHash
	if st.TransformHash == "" {
		st.TransformHash = id.TransformHash
	}
}

// historicalDedupSkip reports whether a historical/backfill cache entry
// may be reused for dt under identity. Unlike live dedup (content-based),
// a reused historical result requires exact identity equivalence.
func historicalDedupSkip(dedup map[string]datumState, reprocess bool, dt datum, identity client.ExecutionIdentity) bool {
	if !identity.Complete() {
		return false
	}
	st, ok := dedup[dt.ID]
	if !ok || reprocess || st.Outcome != stateSuccess || st.Hash != dt.Hash {
		return false
	}
	got := st.executionIdentity()
	if !got.Complete() {
		return false
	}
	return got.Equal(identity)
}

// identityMismatchReasons builds human-readable evidence for a cache
// identity mismatch (used in report/error messages).
func identityMismatchReasons(got, want client.ExecutionIdentity) []string {
	var out []string
	if got.PipelineVersion != want.PipelineVersion {
		out = append(out, "pipelineVersion")
	}
	if got.SpecCommit != want.SpecCommit {
		out = append(out, "specCommit")
	}
	if got.TransformHash != want.TransformHash {
		out = append(out, "transformHash")
	}
	if got.ImageDigest != want.ImageDigest {
		out = append(out, "imageDigest")
	}
	if got.ExecutionConfigHash != want.ExecutionConfigHash {
		out = append(out, "execConfigHash")
	}
	return out
}
