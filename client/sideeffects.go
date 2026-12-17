package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// SideEffectPolicyVersion is the schema version of the explicit
// side-effect policy persisted on historical execution records.
const SideEffectPolicyVersion = 1

// Dedup mode values for SideEffectPolicy.
const (
	DedupModeLive     = "live"
	DedupModeIsolated = "isolated"
)

// SideEffectPolicy is the effective, durable side-effect policy for one job
// execution. It is the single source of truth for which Sandman-managed
// side effects an execution may perform:
//
//   - output branch: live runs write the pipeline's normal output branch;
//     historical runs (replay/backfill/failed-only) write an isolated
//     branch through a validated copy of the pipeline record.
//   - egress: external destinations are written only when enabled.
//   - stats: the per-datum statistics branch is written only when enabled.
//   - dedup: live runs read/update the pipeline dedup table; historical
//     runs use an isolated cache namespace that never reads or overwrites
//     live dedup state.
//   - downstream: finished revisions propagate downstream only when
//     enabled; historical revisions are never processing waves.
//   - pipeline state/health: pipeline-level state mutations (failure,
//     crashed, running/standby transitions) are performed only when
//     enabled; historical failures never alter the live pipeline health.
//
// User transform commands can still perform arbitrary external writes that
// Sandman cannot observe or sandbox; the policy covers Sandman-managed
// side effects only.
type SideEffectPolicy struct {
	Version                       int    `json:"version"`
	Historical                    bool   `json:"historical"`
	OutputBranchIsolated          bool   `json:"outputBranchIsolated"`
	OutputBranch                  string `json:"outputBranch,omitempty"`
	EgressEnabled                 bool   `json:"egressEnabled"`
	StatsEnabled                  bool   `json:"statsEnabled"`
	DedupMode                     string `json:"dedupMode"`
	DownstreamEnabled             bool   `json:"downstreamEnabled"`
	PipelineStateMutationsEnabled bool   `json:"pipelineStateMutationsEnabled"`
}

// LiveSideEffectPolicy returns the default policy for a normal live
// pipeline job: every Sandman-managed side effect is enabled and the
// pipeline's normal output branch and dedup table are used.
func LiveSideEffectPolicy() SideEffectPolicy {
	return SideEffectPolicy{
		Version:                       SideEffectPolicyVersion,
		Historical:                    false,
		OutputBranchIsolated:          false,
		EgressEnabled:                 true,
		StatsEnabled:                  true,
		DedupMode:                     DedupModeLive,
		DownstreamEnabled:             true,
		PipelineStateMutationsEnabled: true,
	}
}

// HistoricalSideEffectPolicy returns the default policy for a historical
// execution (replay, failed-only replay, or backfill): the output branch
// is isolated to outputBranch, external egress is disabled, statistics
// publication is disabled, dedup is isolated from live pipeline state,
// downstream propagation is disabled, and pipeline-level state/health
// mutations are disabled.
func HistoricalSideEffectPolicy(outputBranch string) SideEffectPolicy {
	return SideEffectPolicy{
		Version:                       SideEffectPolicyVersion,
		Historical:                    true,
		OutputBranchIsolated:          true,
		OutputBranch:                  outputBranch,
		EgressEnabled:                 false,
		StatsEnabled:                  false,
		DedupMode:                     DedupModeIsolated,
		DownstreamEnabled:             false,
		PipelineStateMutationsEnabled: false,
	}
}

// SideEffectPolicyMismatchError is the structured error returned when a
// persisted policy is invalid or does not match the execution it governs.
// Field names the mismatched control, Got the recorded/effective value,
// and Want the required value.
type SideEffectPolicyMismatchError struct {
	Field string `json:"field"`
	Got   string `json:"got"`
	Want  string `json:"want"`
}

func (e *SideEffectPolicyMismatchError) Error() string {
	return fmt.Sprintf("side-effect policy mismatch: %s=%q, want %q", e.Field, e.Got, e.Want)
}

func policyMismatch(field string, got, want any) error {
	return &SideEffectPolicyMismatchError{
		Field: field,
		Got:   fmt.Sprint(got),
		Want:  fmt.Sprint(want),
	}
}

// Validate checks that the policy is internally consistent for its mode.
// A historical policy must isolate the output branch, disable egress,
// stats, downstream propagation and pipeline-state mutations, and use the
// isolated dedup namespace. A live policy must use the live dedup
// namespace and must not claim an isolated output branch.
func (p SideEffectPolicy) Validate() error {
	if p.Version != SideEffectPolicyVersion {
		return policyMismatch("version", p.Version, SideEffectPolicyVersion)
	}
	if p.Historical {
		if !p.OutputBranchIsolated {
			return policyMismatch("outputBranchIsolated", p.OutputBranchIsolated, true)
		}
		if strings.TrimSpace(p.OutputBranch) == "" {
			return policyMismatch("outputBranch", p.OutputBranch, "<non-empty isolated branch>")
		}
		if p.EgressEnabled {
			return policyMismatch("egressEnabled", p.EgressEnabled, false)
		}
		if p.StatsEnabled {
			return policyMismatch("statsEnabled", p.StatsEnabled, false)
		}
		if p.DedupMode != DedupModeIsolated {
			return policyMismatch("dedupMode", p.DedupMode, DedupModeIsolated)
		}
		if p.DownstreamEnabled {
			return policyMismatch("downstreamEnabled", p.DownstreamEnabled, false)
		}
		if p.PipelineStateMutationsEnabled {
			return policyMismatch("pipelineStateMutationsEnabled", p.PipelineStateMutationsEnabled, false)
		}
		return nil
	}
	if p.OutputBranchIsolated {
		return policyMismatch("outputBranchIsolated", p.OutputBranchIsolated, false)
	}
	if p.OutputBranch != "" {
		return policyMismatch("outputBranch", p.OutputBranch, "")
	}
	if p.DedupMode != DedupModeLive {
		return policyMismatch("dedupMode", p.DedupMode, DedupModeLive)
	}
	return nil
}

// Equal reports whether two policies carry identical effective controls.
func (p SideEffectPolicy) Equal(o SideEffectPolicy) bool {
	return p == o
}

// The Allows* helpers are the fail-closed enforcement gates for Sandman-managed
// side effects. An invalid or mismatched policy authorizes nothing; callers
// never fall back to an "unset means live" shortcut once a policy is present.

// AllowsEgress reports whether the policy is valid and external egress may run.
func (p SideEffectPolicy) AllowsEgress() bool {
	return p.Validate() == nil && p.EgressEnabled
}

// AllowsStats reports whether the policy is valid and statistics publication
// may run.
func (p SideEffectPolicy) AllowsStats() bool {
	return p.Validate() == nil && p.StatsEnabled
}

// AllowsDownstream reports whether the policy is valid and finished revisions
// may propagate downstream.
func (p SideEffectPolicy) AllowsDownstream() bool {
	return p.Validate() == nil && p.DownstreamEnabled
}

// AllowsPipelineStateMutations reports whether the policy is valid and live
// pipeline state/health transitions may be performed.
func (p SideEffectPolicy) AllowsPipelineStateMutations() bool {
	return p.Validate() == nil && p.PipelineStateMutationsEnabled
}

// UsesIsolatedDedup reports whether the policy is valid and requires the
// isolated historical cache namespace instead of the live dedup table.
func (p SideEffectPolicy) UsesIsolatedDedup() bool {
	return p.Validate() == nil && p.DedupMode == DedupModeIsolated
}

// UsesLiveDedup reports whether the policy is valid and uses the live pipeline
// dedup table.
func (p SideEffectPolicy) UsesLiveDedup() bool {
	return p.Validate() == nil && p.DedupMode == DedupModeLive
}

// ExecutionIdentity is the version-aware cache-equivalence identity of one
// execution: the pipeline version and specification commit, the transform
// identity, the immutable image digest, and the relevant execution
// configuration. Two datum results may be treated as equivalent only when
// every component matches; changing any component never hits the prior
// cache entry.
type ExecutionIdentity struct {
	PipelineVersion     int    `json:"pipelineVersion,omitempty"`
	SpecCommit          string `json:"specCommit,omitempty"`
	TransformHash       string `json:"transformHash,omitempty"`
	ImageDigest         string `json:"imageDigest,omitempty"`
	ExecutionConfigHash string `json:"execConfigHash,omitempty"`
}

// Equal reports whether every identity component matches.
func (id ExecutionIdentity) Equal(o ExecutionIdentity) bool {
	return id == o
}

// Complete reports whether every identity component is present. An incomplete
// identity cannot prove cache equivalence: consumers must treat it as a cache
// miss and never reuse a prior datum result under it.
func (id ExecutionIdentity) Complete() bool {
	return id.PipelineVersion > 0 &&
		strings.TrimSpace(id.SpecCommit) != "" &&
		strings.TrimSpace(id.TransformHash) != "" &&
		strings.TrimSpace(id.ImageDigest) != "" &&
		strings.TrimSpace(id.ExecutionConfigHash) != ""
}

// Key returns the deterministic content digest of the identity. It is the
// cache-equivalence key; any component mismatch changes the key.
func (id ExecutionIdentity) Key() string {
	b, err := json.Marshal(id)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ReplayCarriedFile identifies one carried output file from an original
// job's immutable output record.
type ReplayCarriedFile struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Size uint64 `json:"size"`
}

// ReplayCarriedOutput is one datum result carried from the original job
// by a failed-only replay. OriginalJobID and OriginalOutputCommit identify
// its source; Identity is the recorded execution identity and Verified is
// true only when the result's identity matched the replay's recorded
// identity.
type ReplayCarriedOutput struct {
	DatumID              string              `json:"datumId"`
	OriginalJobID        string              `json:"originalJobId"`
	OriginalOutputCommit string              `json:"originalOutputCommit,omitempty"`
	Outcome              string              `json:"outcome,omitempty"`
	Files                []ReplayCarriedFile `json:"files"`
	Identity             ExecutionIdentity   `json:"identity"`
	Verified             bool                `json:"verified"`
}
