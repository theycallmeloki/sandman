package execution

// Execution plan builders. Each mode has a constructor that freezes the
// in-memory pipeline/version/input intent into a validated schema-version-1
// plan with the mode's policy defaults. Builders perform no I/O, mutate no
// caller state, and never copy secret material into the plan.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"sandman/client"
)

// BuildInput is the in-memory execution intent a plan builder freezes. It
// deliberately mirrors the fields already available at job-creation sites:
// the pipeline specification and resolved version, the specification commit
// and immutable image digest, the per-leaf bindings, and the mode's lineage
// fields. Pipeline.OutputBranch is the pipeline's normal output branch;
// OutputBranch overrides it for live modes and is the required isolated
// destination for backfill plans.
type BuildInput struct {
	Pipeline         client.Pipeline
	PipelineVersion  int
	SpecCommit       string
	ImageDigest      *string
	Bindings         []Binding
	OutputBranch     string
	ReplayOf         string
	ReplayOnlyDatums []string
	BackfillID       string
}

// BuildPlan dispatches to the builder for mode and validates the result.
func BuildPlan(mode PlanMode, in BuildInput) (Plan, error) {
	if !mode.Valid() {
		return Plan{}, fmt.Errorf("build execution plan: unsupported mode %q", mode)
	}
	tr, err := redactPlanTransform(in.Pipeline.Transform)
	if err != nil {
		return Plan{}, fmt.Errorf("build %s execution plan: %w", mode, err)
	}
	plan := Plan{
		SchemaVersion:    PlanSchemaVersion,
		Mode:             mode,
		Pipeline:         in.Pipeline.Name,
		PipelineVersion:  in.PipelineVersion,
		SpecCommit:       in.SpecCommit,
		Image:            tr.Image,
		ImageDigest:      clonePlanStringPtr(in.ImageDigest),
		Input:            cloneInput(in.Pipeline.Input),
		Bindings:         cloneBindings(in.Bindings),
		ReplayOf:         in.ReplayOf,
		ReplayOnlyDatums: append([]string(nil), in.ReplayOnlyDatums...),
		BackfillID:       in.BackfillID,
		Resources:        planResourcesFrom(in.Pipeline),
		Transform:        tr,
	}
	if plan.Bindings == nil {
		plan.Bindings = []Binding{}
	}
	if mode == ModeService && plan.Input != nil && len(plan.Bindings) == 0 && in.Bindings == nil {
		// A service job is created with no head binding (it serves the input
		// dynamically); freeze the complete set of explicitly empty leaf
		// bindings just as job creation does.
		plan.Bindings = BindInputs(plan.Input, nil)
	}
	if mode == ModeFailedOnly {
		sorted := append([]string(nil), plan.ReplayOnlyDatums...)
		sort.Strings(sorted)
		plan.ReplayOnlyDatums = sorted
	}
	plan.OutputBranch = planOutputBranch(mode, in)
	if mode == ModeBackfill {
		dest := plan.OutputBranch
		normal := in.Pipeline.OutputBranch
		if normal == "" {
			normal = "master"
		}
		if dest != "" && dest == normal {
			return Plan{}, fmt.Errorf("build %s execution plan: destination branch %q conflicts with pipeline normal output branch %q", mode, dest, normal)
		}
	}
	if mode.Historical() {
		plan.SideEffects = SideEffects{}
		plan.CachePolicy = CachePolicy{
			Mode:      CachePolicyIsolatedHistorical,
			Namespace: plan.expectedCacheNamespace(),
		}
		switch mode {
		case ModeReplay:
			plan.CachePolicy.Reason = "historical replay uses an isolated cache namespace and never reads or writes live pipeline dedup"
		case ModeFailedOnly:
			plan.CachePolicy.Reason = "failed-only replay executes selected failed datums and carries successes from the original job's immutable outputs; live pipeline dedup is isolated"
		case ModeBackfill:
			plan.CachePolicy.Reason = "historical backfill uses an isolated cache namespace and never reads or writes live pipeline dedup"
		}
	} else {
		plan.SideEffects = liveSideEffectsForMode(mode)
		switch mode {
		case ModeService, ModeSpout:
			plan.CachePolicy = CachePolicy{Mode: CachePolicyNone}
		default:
			plan.CachePolicy = CachePolicy{Mode: CachePolicyLive}
		}
	}
	if err := plan.Validate(); err != nil {
		return Plan{}, fmt.Errorf("build %s execution plan: %w", mode, err)
	}
	return plan, nil
}

// BuildNormalPlan builds a plan for a normal commit-triggered (or scheduled)
// live execution.
func BuildNormalPlan(in BuildInput) (Plan, error) { return BuildPlan(ModeNormal, in) }

// BuildManualPlan builds a plan for a manual pipeline run. Manual outputs
// never propagate downstream.
func BuildManualPlan(in BuildInput) (Plan, error) { return BuildPlan(ModeManual, in) }

// BuildTransactionPlan builds a plan for a transaction-coordinated head job.
func BuildTransactionPlan(in BuildInput) (Plan, error) { return BuildPlan(ModeTransaction, in) }

// BuildReplayPlan builds a plan for a full replay of a terminal job.
func BuildReplayPlan(in BuildInput) (Plan, error) { return BuildPlan(ModeReplay, in) }

// BuildFailedOnlyPlan builds a plan for a failed-only replay; ReplayOf and a
// non-empty ReplayOnlyDatums selection are required.
func BuildFailedOnlyPlan(in BuildInput) (Plan, error) { return BuildPlan(ModeFailedOnly, in) }

// BuildBackfillPlan builds a plan for one backfill item; BackfillID and the
// isolated destination OutputBranch are required.
func BuildBackfillPlan(in BuildInput) (Plan, error) { return BuildPlan(ModeBackfill, in) }

// BuildServicePlan builds a plan for a service pipeline's long-lived job.
func BuildServicePlan(in BuildInput) (Plan, error) { return BuildPlan(ModeService, in) }

// BuildSpoutPlan builds a plan for a spout pipeline's job. A spout declares
// no input.
func BuildSpoutPlan(in BuildInput) (Plan, error) { return BuildPlan(ModeSpout, in) }

func planOutputBranch(mode PlanMode, in BuildInput) string {
	switch mode {
	case ModeReplay, ModeFailedOnly:
		if in.OutputBranch != "" {
			return in.OutputBranch
		}
		return replayPlanBranch(in.ReplayOf)
	case ModeBackfill:
		return in.OutputBranch
	}
	if in.OutputBranch != "" {
		return in.OutputBranch
	}
	if in.Pipeline.OutputBranch != "" {
		return in.Pipeline.OutputBranch
	}
	return "master"
}

func planResourcesFrom(p client.Pipeline) PlanResources {
	r := PlanResources{
		MaxQueueSize: p.MaxQueueSize,
		Autoscaling:  p.Autoscaling,
		Placement:    p.Placement,
	}
	if p.Parallelism != nil {
		v := *p.Parallelism
		r.Parallelism = &v
	}
	if p.ChunkSpec != nil {
		v := *p.ChunkSpec
		r.ChunkSpec = &v
	}
	if p.Transform != nil {
		if p.Transform.ResourceRequests != nil {
			v := *p.Transform.ResourceRequests
			r.Requests = &v
		}
		if p.Transform.ResourceLimits != nil {
			v := *p.Transform.ResourceLimits
			r.Limits = &v
		}
	}
	return r
}

// redactPlanTransform builds the plan's redacted transform view: the full
// transform is hashed for identity, environment values are dropped and
// recorded by name only, and secret bindings are recorded by secret/env-var
// name only. Nothing returned can carry an environment value or secret
// reference detail.
func redactPlanTransform(tr *client.Transform) (PlanTransform, error) {
	if tr == nil {
		return PlanTransform{}, fmt.Errorf("pipeline transform is required")
	}
	raw, err := json.Marshal(tr)
	if err != nil {
		return PlanTransform{}, fmt.Errorf("hash transform: %w", err)
	}
	sum := sha256.Sum256(raw)
	out := PlanTransform{
		Hash:               hex.EncodeToString(sum[:]),
		Image:              tr.Image,
		Cmd:                append([]string(nil), tr.Cmd...),
		Workdir:            tr.Workdir,
		User:               tr.User,
		AcceptReturnCode:   tr.AcceptReturnCode,
		DatumTries:         tr.DatumTries,
		DatumTimeout:       tr.DatumTimeout,
		JobTimeout:         tr.JobTimeout,
		QueueTimeout:       tr.QueueTimeout,
		PlacementTimeout:   tr.PlacementTimeout,
		PreparationTimeout: tr.PreparationTimeout,
		EvaluationTimeout:  tr.EvaluationTimeout,
		PublicationTimeout: tr.PublicationTimeout,
		TotalTimeout:       tr.TotalTimeout,
	}
	envNames := make([]string, 0, len(tr.Env))
	for k := range tr.Env {
		envNames = append(envNames, k)
	}
	sort.Strings(envNames)
	out.EnvNames = envNames
	var secretNames, secretEnvNames []string
	for _, s := range tr.Secrets {
		if s.Name != "" {
			secretNames = append(secretNames, s.Name)
		}
		if s.EnvVar != "" {
			secretEnvNames = append(secretEnvNames, s.EnvVar)
		}
	}
	out.SecretNames = sortedUniqueStrings(secretNames...)
	out.SecretEnvNames = sortedUniqueStrings(secretEnvNames...)
	return out, nil
}

func clonePlanStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
