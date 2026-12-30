package datum

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"sandman/client"
	"sandman/internal/jobs/record"
)

// TransformHash identifies the transform a job runs under: the sha256 of
// its JSON form. Datum records stamp it so the output merge can tell
// re-run-equivalent carried content (same transform) from stale carried
// content (a changed transform) — the record's Files are only trusted as
// "what a re-run would produce" under the producing transform.
func TransformHash(tr *client.Transform) string {
	b, err := json.Marshal(tr)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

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
func executionConfigHash(pl client.Pipeline, tr *client.Transform) string {
	cfg := executionConfigIdentity{
		TransformHash: TransformHash(tr),
		Autoscaling:   pl.Autoscaling,
		MaxQueueSize:  pl.MaxQueueSize,
		ChunkSpec:     pl.ChunkSpec,
		Placement:     pl.Placement,
	}
	if pl.Parallelism != nil {
		cfg.Parallelism = pl.Parallelism.Constant
		cfg.ParallelismCoefficient = pl.Parallelism.Coefficient
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Identity fills missing fields from the job and pipeline snapshot. A recorded
// identity wins, including when a replay has pinned the transform image.
func Identity(pl client.Pipeline, version int, spec string, rec *record.Job) client.ExecutionIdentity {
	var id client.ExecutionIdentity
	tr := pl.Transform
	if rec != nil {
		if rec.ExecutionIdentity != nil {
			id = *rec.ExecutionIdentity
		}
		if id.PipelineVersion == 0 {
			id.PipelineVersion = rec.Version
		}
		if id.SpecCommit == "" {
			id.SpecCommit = rec.SpecCommit
		}
		if id.ImageDigest == "" && rec.ImageDigest != nil {
			id.ImageDigest = strings.TrimSpace(*rec.ImageDigest)
		}
		if rec.Transform != nil {
			tr = rec.Transform
		}
	}
	if id.PipelineVersion == 0 {
		id.PipelineVersion = version
	}
	if id.SpecCommit == "" {
		id.SpecCommit = spec
	}
	if id.TransformHash == "" {
		id.TransformHash = TransformHash(tr)
	}
	if id.ExecutionConfigHash == "" {
		id.ExecutionConfigHash = executionConfigHash(pl, tr)
	}
	return id
}
