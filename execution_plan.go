package main

// Immutable execution-plan routing.
//
// Every execution-creation path builds its plan once through the registered
// internal/execution builders and persists it on the job record together
// with its deterministic identity hash. Dispatch and settlement consume the
// plan's request/bindings, output branch, cache policy, and side-effect
// policy. Historical records without a plan remain readable and executable
// through their legacy fields; new plans never reconstruct missing identity
// from the current pipeline head.
//
// The reproducibility manifest records the plan identity hash and a
// deterministic comparison of intended plan versus observed evidence.
// Verification detects transform, image, input, and policy mismatches as a
// structured client.ExecutionPlanMismatchError; explain and replay surface
// the same comparison.

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
	datumplan "sandman/internal/datum"
	"sandman/internal/execution"
	jobrecord "sandman/internal/jobs/record"
	"sandman/internal/runner"
)

// jobPlanOptions carries the mode-specific lineage and overrides a job plan
// builder needs beyond the pipeline snapshot and its bindings.
type jobPlanOptions struct {
	Bindings         []inputBinding
	BindingsSet      bool
	ImageDigest      *string
	OutputBranch     string
	ReplayOf         string
	ReplayOnlyDatums []string
	BackfillID       string
}

// jobExecutionPlanner is the narrow root-facing planning seam over
// internal/execution. It freezes a job record's immutable plan from the
// pipeline snapshot and bindings, validates a persisted plan on load, and
// reconciles a frozen plan with the dispatch snapshot. It performs no
// persistence and owns no job state.
type jobExecutionPlanner interface {
	NewRecord(pl pipelineRec, heads []client.Commit, id string, mode execution.PlanMode, opts jobPlanOptions) (*jobRec, error)
	ValidateLoaded(rec *jobRec) error
	VerifyPipeline(rec *jobRec, pl pipelineRec) error
}

// rootJobExecutionPlanner is the production adapter over the registered
// internal/execution plan/request builders.
type rootJobExecutionPlanner struct{}

func (rootJobExecutionPlanner) NewRecord(pl pipelineRec, heads []client.Commit, id string, mode execution.PlanMode, opts jobPlanOptions) (*jobRec, error) {
	return newJobRecForMode(pl, heads, id, mode, opts)
}

func (rootJobExecutionPlanner) ValidateLoaded(rec *jobRec) error {
	return jobrecord.ValidatePlan(rec)
}

func (rootJobExecutionPlanner) VerifyPipeline(rec *jobRec, pl pipelineRec) error {
	return verifyPlanMatchesPipeline(rec, pl)
}

// defaultJobExecutionPlanner returns the stateless production planner.
func defaultJobExecutionPlanner() jobExecutionPlanner { return rootJobExecutionPlanner{} }

// jobPlanner returns the daemon's production planner adapter.
func (d *daemon) jobPlanner() jobExecutionPlanner { return defaultJobExecutionPlanner() }

// planAndVerifyJobRecord builds one job record through planner and, when a
// plan was frozen, reconciles it with the dispatch pipeline snapshot. The
// record is returned even on verification failure so the caller can settle
// it durably through normal settlement.
func planAndVerifyJobRecord(planner jobExecutionPlanner, pl pipelineRec, heads []client.Commit, id string, mode execution.PlanMode, opts jobPlanOptions) (*jobRec, error) {
	if planner == nil {
		planner = defaultJobExecutionPlanner()
	}
	rec, err := planner.NewRecord(pl, heads, id, mode, opts)
	if err != nil {
		return rec, err
	}
	if rec != nil && rec.ExecutionPlan != nil {
		if err := planner.VerifyPipeline(rec, pl); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// legacyPlanIdentityMissing reports whether a pipeline record predates the
// immutable execution identity (it has no positive version or specification
// commit). Such synthetic/legacy records cannot produce a valid schema-1
// plan and continue through the documented legacy compatibility path.
func legacyPlanIdentityMissing(pl pipelineRec) bool {
	return pl.Version <= 0 || strings.TrimSpace(pl.SpecCommit) == ""
}

// cloneJobBindings deep-copies a binding slice (paths included).
func cloneJobBindings(in []inputBinding) []inputBinding {
	if in == nil {
		return nil
	}
	out := make([]inputBinding, len(in))
	for i, b := range in {
		out[i] = b
		if b.Path != nil {
			out[i].Path = append([]int(nil), b.Path...)
		}
	}
	return out
}

// attachJobPlan stores the validated plan and its identity hash on rec and
// projects its side-effect policy onto the persisted policy field.
func attachJobPlan(rec *jobRec, plan execution.Plan) {
	if rec == nil {
		return
	}
	p := plan.Clone()
	policy := p.ClientSideEffectPolicy()
	rec.ExecutionPlan = &p
	rec.ExecutionPlanHash = p.IdentityHash()
	rec.SideEffects = &policy
}

// buildJobPlan builds one validated plan for a job-creation mode from the
// pipeline snapshot and frozen bindings. The caller supplies every mode
// lineage field; the registered builders apply and validate mode defaults.
func buildJobPlan(pl pipelineRec, mode execution.PlanMode, bindings []inputBinding, opts jobPlanOptions) (execution.Plan, error) {
	return execution.BuildPlan(mode, execution.BuildInput{
		Pipeline:         pl.Pipeline,
		PipelineVersion:  pl.Version,
		SpecCommit:       pl.SpecCommit,
		ImageDigest:      cloneStringValue(opts.ImageDigest),
		Bindings:         cloneJobBindings(bindings),
		OutputBranch:     opts.OutputBranch,
		ReplayOf:         opts.ReplayOf,
		ReplayOnlyDatums: append([]string(nil), opts.ReplayOnlyDatums...),
		BackfillID:       opts.BackfillID,
	})
}

// newJobRecForMode builds a job record for mode, including its frozen
// execution plan. It returns an error when a valid non-legacy pipeline
// cannot be planned; legacy records lacking version/spec identity return a
// record without a plan through the compatibility path.
func newJobRecForMode(pl pipelineRec, heads []client.Commit, id string, mode execution.PlanMode, opts jobPlanOptions) (*jobRec, error) {
	rec := &jobRec{
		ID: id, Pipeline: pl.Pipeline.Name, State: stateQueued,
		Started: now(), Image: jobImageRef(pl.Pipeline.Transform),
		Version: pl.Version, SpecCommit: pl.SpecCommit,
		Transform: pl.Pipeline.Transform, Input: pl.Pipeline.Input,
	}
	var bindings []inputBinding
	switch {
	case opts.BindingsSet:
		bindings = cloneJobBindings(opts.Bindings)
	case pl.Pipeline.Input != nil:
		bindings = bindInputs(pl.Pipeline.Input, heads)
	}
	if pl.Pipeline.Input != nil {
		if bindings == nil {
			bindings = []inputBinding{}
		}
		rec.InputBindings = bindings
		rec.InputBindingVersion = inputBindingsVersion
	}
	seen := map[string]bool{}
	for _, bind := range rec.InputBindings {
		if bind.Commit != "" && !seen[bind.Commit] {
			seen[bind.Commit] = true
			rec.InputCommits = append(rec.InputCommits, bind.Commit)
		}
	}
	if legacyPlanIdentityMissing(pl) {
		return rec, nil
	}
	plan, err := buildJobPlan(pl, mode, bindings, opts)
	if err != nil {
		return rec, err
	}
	attachJobPlan(rec, plan)
	return rec, nil
}

// inputShapeJSON renders an input declaration canonically for plan/record
// identity comparison.
func inputShapeJSON(in *client.Input) string {
	if in == nil {
		return "null"
	}
	b, err := json.Marshal(in)
	if err != nil {
		return ""
	}
	return string(b)
}

// verifyPlanMatchesPipeline checks that a job's frozen plan still describes
// the pipeline snapshot it is being dispatched with. A mismatch is a
// structured execution-plan error rather than a silent fallback to the
// current pipeline definition.
func verifyPlanMatchesPipeline(rec *jobRec, pl pipelineRec) error {
	if rec == nil || rec.ExecutionPlan == nil {
		return nil
	}
	plan := rec.ExecutionPlan
	var mismatches []client.PlanMismatch
	add := func(field, pv, mv string) {
		if pv != mv {
			mismatches = append(mismatches, client.PlanMismatch{Field: field, Plan: pv, Manifest: mv})
		}
	}
	add("pipeline", plan.Pipeline, pl.Pipeline.Name)
	add("pipelineVersion", strconv.Itoa(plan.PipelineVersion), strconv.Itoa(pl.Version))
	add("specCommit", plan.SpecCommit, pl.SpecCommit)
	add("transform.hash", plan.Transform.Hash, datumplan.TransformHash(pl.Pipeline.Transform))
	add("input", inputShapeJSON(plan.Input), inputShapeJSON(pl.Pipeline.Input))
	add("outputBranch", plan.OutputBranch, outputBranch(pl))
	add("replayOf", plan.ReplayOf, rec.ReplayOf)
	switch plan.Mode {
	case execution.ModeReplay, execution.ModeFailedOnly:
		wantMode := client.ReplayModeFull
		if plan.Mode == execution.ModeFailedOnly {
			wantMode = client.ReplayModeFailedOnly
		}
		add("mode", wantMode, rec.ReplayMode)
		add("replayBranch", plan.OutputBranch, rec.ReplayBranch)
		if plan.Mode == execution.ModeFailedOnly {
			add("replayOnlyDatums", stringListValue(plan.ReplayOnlyDatums), stringListValue(rec.ReplayOnlyDatums))
		}
	default:
		if rec.ReplayMode != "" {
			add("mode", "", rec.ReplayMode)
		}
		if rec.ReplayBranch != "" {
			add("replayBranch", "", rec.ReplayBranch)
		}
		if rec.ReplayOnlyDatums != nil {
			add("replayOnlyDatums", "", stringListValue(rec.ReplayOnlyDatums))
		}
	}
	if plan.Mode == execution.ModeBackfill {
		add("backfillId", plan.BackfillID, rec.BackfillID)
		if rec.BackfillDestinationBranch != "" {
			add("outputBranch", plan.OutputBranch, rec.BackfillDestinationBranch)
		}
	} else if rec.BackfillID != "" {
		add("backfillId", "", rec.BackfillID)
	}
	if len(mismatches) > 0 {
		sort.SliceStable(mismatches, func(i, j int) bool { return mismatches[i].Field < mismatches[j].Field })
		e := &client.ExecutionPlanMismatchError{Mismatches: mismatches}
		e.Field, e.Plan, e.Manifest = mismatches[0].Field, mismatches[0].Plan, mismatches[0].Manifest
		return e
	}
	return nil
}

// jobOutputBranch returns the job's planned output branch, falling back to
// the pipeline's branch for legacy records without a plan.
func jobOutputBranch(rec *jobRec, pl pipelineRec) string {
	if rec != nil && rec.ExecutionPlan != nil {
		return rec.ExecutionPlan.OutputBranch
	}
	return outputBranch(pl)
}

// executionPlanSummaryFor builds the stable redacted wire view of a plan.
func executionPlanSummaryFor(plan *execution.Plan, hash string) *client.ExecutionPlanSummary {
	if plan == nil {
		return nil
	}
	if hash == "" {
		hash = plan.IdentityHash()
	}
	bindings := make([]client.ManifestInput, 0, len(plan.Bindings))
	for _, b := range plan.Bindings {
		bindings = append(bindings, client.ManifestInput{
			Path: append([]int{}, b.Path...), Key: b.Key, Name: b.Name,
			Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
		})
	}
	return &client.ExecutionPlanSummary{
		SchemaVersion:   plan.SchemaVersion,
		Hash:            hash,
		Mode:            string(plan.Mode),
		Pipeline:        plan.Pipeline,
		PipelineVersion: plan.PipelineVersion,
		SpecCommit:      plan.SpecCommit,
		Image:           plan.Image,
		ImageDigest:     cloneStringValue(plan.ImageDigest),
		OutputBranch:    plan.OutputBranch,
		CachePolicy:     plan.CachePolicy.Mode,
		CacheNamespace:  plan.CachePolicy.Namespace,
		SideEffects: client.PlanSideEffects{
			Egress:     plan.SideEffects.Egress,
			Downstream: plan.SideEffects.Downstream,
			LiveDedup:  plan.SideEffects.LiveDedup,
			Stats:      plan.SideEffects.Stats,
			Health:     plan.SideEffects.Health,
		},
		TransformHash:    plan.Transform.Hash,
		Bindings:         bindings,
		ReplayOf:         plan.ReplayOf,
		ReplayOnlyDatums: append([]string(nil), plan.ReplayOnlyDatums...),
		BackfillID:       plan.BackfillID,
	}
}

// planBindingSummary renders plan bindings deterministically for mismatch
// evidence.
func planBindingSummary(bindings []inputBinding) string {
	if len(bindings) == 0 {
		return "[]"
	}
	parts := make([]string, len(bindings))
	for i, b := range bindings {
		parts[i] = fmt.Sprintf("%v:%s:%s@%s=%s", b.Path, b.Key, b.Repo, b.Branch, b.Commit)
	}
	return strings.Join(parts, ";")
}

func manifestInputSummary(bindings []client.ManifestInput) string {
	if len(bindings) == 0 {
		return "[]"
	}
	parts := make([]string, len(bindings))
	for i, b := range bindings {
		parts[i] = fmt.Sprintf("%v:%s:%s@%s=%s", b.Path, b.Key, b.Repo, b.Branch, b.Commit)
	}
	return strings.Join(parts, ";")
}

func uniqueBindingCommits(bindings []inputBinding) []string {
	var out []string
	seen := map[string]bool{}
	for _, b := range bindings {
		if b.Commit == "" || seen[b.Commit] {
			continue
		}
		seen[b.Commit] = true
		out = append(out, b.Commit)
	}
	return out
}

func boolString(v bool) string { return strconv.FormatBool(v) }

func digestString(p *string) string {
	if p == nil {
		return "null"
	}
	return *p
}

func stringListValue(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	return strings.Join(values, ",")
}

// compareExecutionPlanToManifest compares intended plan fields against
// recorded manifest evidence. Image digest follows the plan contract: a
// null live plan digest means "unobserved before execution" and any
// observed manifest digest is accepted; a pinned plan digest must match the
// manifest exactly. Every mismatch is safe to display (redacted values
// only) and sorted by field.
func compareExecutionPlanToManifest(plan *execution.Plan, m *client.ReproducibilityManifest) client.PlanComparison {
	if plan == nil {
		return client.PlanComparison{Mismatches: []client.PlanMismatch{}}
	}
	hash := plan.IdentityHash()
	c := client.PlanComparison{PlanHash: hash, Mode: string(plan.Mode), Mismatches: []client.PlanMismatch{}}
	if m == nil {
		c.Mismatches = append(c.Mismatches, client.PlanMismatch{Field: "manifest", Plan: hash, Manifest: "missing"})
		c.Matches = false
		return c
	}
	add := func(field, pv, mv string) {
		if pv != mv {
			c.Mismatches = append(c.Mismatches, client.PlanMismatch{Field: field, Plan: pv, Manifest: mv})
		}
	}
	if m.ExecutionPlanHash != "" {
		add("executionPlanHash", hash, m.ExecutionPlanHash)
	}
	add("pipeline", plan.Pipeline, m.Pipeline)
	add("pipelineVersion", strconv.Itoa(plan.PipelineVersion), strconv.Itoa(m.PipelineVersion))
	add("specCommit", plan.SpecCommit, m.PipelineVersionRef)

	// Image reference and digest evidence.
	add("image", plan.Image, m.Image)
	switch {
	case plan.ImageDigest != nil:
		add("imageDigest", *plan.ImageDigest, digestString(m.ImageDigest))
	case m.ImageDigest != nil:
		// Live plan imageDigest is explicitly unknown before execution; the
		// observed manifest digest is evidence, not a mismatch, but it still
		// must be a well-formed OCI digest when present.
		if !runner.ValidImageDigest(strings.TrimSpace(*m.ImageDigest)) {
			add("imageDigest", "null|<valid OCI digest>", *m.ImageDigest)
		}
	}

	// Transform intent versus redacted manifest transform evidence.
	pt, mt := plan.Transform, m.Transform
	add("transform.hash", pt.Hash, mt.Hash)
	add("transform.image", pt.Image, mt.Image)
	add("transform.cmd", stringListValue(pt.Cmd), stringListValue(mt.Cmd))
	add("transform.workdir", pt.Workdir, mt.Workdir)
	add("transform.user", pt.User, mt.User)
	add("transform.acceptReturnCode", strconv.Itoa(pt.AcceptReturnCode), strconv.Itoa(mt.AcceptReturnCode))
	add("transform.datumTries", strconv.Itoa(pt.DatumTries), strconv.Itoa(mt.DatumTries))
	add("transform.datumTimeout", pt.DatumTimeout, mt.DatumTimeout)
	add("transform.jobTimeout", pt.JobTimeout, mt.JobTimeout)
	add("transform.queueTimeout", pt.QueueTimeout, mt.QueueTimeout)
	add("transform.placementTimeout", pt.PlacementTimeout, mt.PlacementTimeout)
	add("transform.preparationTimeout", pt.PreparationTimeout, mt.PreparationTimeout)
	add("transform.evaluationTimeout", pt.EvaluationTimeout, mt.EvaluationTimeout)
	add("transform.publicationTimeout", pt.PublicationTimeout, mt.PublicationTimeout)
	add("transform.totalTimeout", pt.TotalTimeout, mt.TotalTimeout)
	add("transform.secretNames", stringListValue(pt.SecretNames), stringListValue(mt.SecretNames))
	add("transform.secretEnvNames", stringListValue(pt.SecretEnvNames), stringListValue(mt.SecretEnvNames))

	// Complete input bindings and frozen commit set.
	add("input", planBindingSummary(plan.Bindings), manifestInputSummary(m.Inputs))
	add("input.commits", stringListValue(uniqueBindingCommits(plan.Bindings)), stringListValue(m.InputCommits))

	// Replay lineage.
	switch plan.Mode {
	case execution.ModeReplay, execution.ModeFailedOnly:
		add("replayOf", plan.ReplayOf, m.ReplayOf)
		wantMode := client.ReplayModeFull
		if plan.Mode == execution.ModeFailedOnly {
			wantMode = client.ReplayModeFailedOnly
		}
		add("mode", wantMode, m.ReplayMode)
		add("outputBranch", plan.OutputBranch, m.ReplayBranch)
	default:
		if plan.ReplayOf == "" && m.ReplayOf != "" {
			add("replayOf", "", m.ReplayOf)
		}
		if m.ReplayMode != "" {
			add("mode", "", m.ReplayMode)
		}
		if m.ReplayBranch != "" {
			add("outputBranch", plan.OutputBranch, m.ReplayBranch)
		}
	}

	// Side-effect policy evidence.
	policy := plan.ClientSideEffectPolicy()
	if m.SideEffects == nil {
		add("policy", fmt.Sprintf("%+v", policy), "missing")
	} else {
		mp := *m.SideEffects
		add("policy.version", strconv.Itoa(policy.Version), strconv.Itoa(mp.Version))
		add("policy.historical", boolString(policy.Historical), boolString(mp.Historical))
		add("policy.outputBranchIsolated", boolString(policy.OutputBranchIsolated), boolString(mp.OutputBranchIsolated))
		add("policy.outputBranch", policy.OutputBranch, mp.OutputBranch)
		add("policy.egressEnabled", boolString(policy.EgressEnabled), boolString(mp.EgressEnabled))
		add("policy.statsEnabled", boolString(policy.StatsEnabled), boolString(mp.StatsEnabled))
		add("policy.dedupMode", policy.DedupMode, mp.DedupMode)
		add("policy.downstreamEnabled", boolString(policy.DownstreamEnabled), boolString(mp.DownstreamEnabled))
		add("policy.pipelineStateMutationsEnabled", boolString(policy.PipelineStateMutationsEnabled), boolString(mp.PipelineStateMutationsEnabled))
	}

	sort.SliceStable(c.Mismatches, func(i, j int) bool { return c.Mismatches[i].Field < c.Mismatches[j].Field })
	c.Matches = len(c.Mismatches) == 0
	return c
}

// compareJobPlanToManifest compares a job record's plan against a manifest.
// It returns nil when either document is absent (legacy records).
func compareJobPlanToManifest(rec *jobRec, m *client.ReproducibilityManifest) *client.PlanComparison {
	if rec == nil || rec.ExecutionPlan == nil || m == nil {
		return nil
	}
	c := compareExecutionPlanToManifest(rec.ExecutionPlan, m)
	// A live plan leaves imageDigest unknown before execution; the job
	// record holds the observed digest. The manifest evidence must match
	// that observation even when the plan digest itself is null.
	if rec.ImageDigest != nil || m.ImageDigest != nil {
		want, got := digestString(rec.ImageDigest), digestString(m.ImageDigest)
		if want != got {
			exists := false
			for _, mm := range c.Mismatches {
				if mm.Field == "imageDigest" {
					exists = true
					break
				}
			}
			if !exists {
				c.Mismatches = append(c.Mismatches, client.PlanMismatch{
					Field: "imageDigest", Plan: want, Manifest: got,
				})
				sort.SliceStable(c.Mismatches, func(i, j int) bool {
					return c.Mismatches[i].Field < c.Mismatches[j].Field
				})
				c.Matches = false
			}
		}
	}
	return &c
}

// verifyJobPlanAgainstManifest returns the comparison and a structured
// mismatch error when intended plan and recorded manifest disagree.
func verifyJobPlanAgainstManifest(rec *jobRec, m *client.ReproducibilityManifest) (*client.PlanComparison, error) {
	c := compareJobPlanToManifest(rec, m)
	if c == nil || c.Matches {
		return c, nil
	}
	return c, client.NewExecutionPlanMismatchError(*c)
}

// planSideEffectPolicyMismatch compares a persisted side-effect policy with
// the policy derived from the execution plan, returning the structured
// policy mismatch error that names the first differing control.
func planSideEffectPolicyMismatch(planPolicy, got client.SideEffectPolicy) error {
	check := func(field string, a, b any) error {
		if fmt.Sprint(a) != fmt.Sprint(b) {
			return &client.SideEffectPolicyMismatchError{
				Field: field, Got: fmt.Sprint(b), Want: fmt.Sprint(a),
			}
		}
		return nil
	}
	if err := check("historical", planPolicy.Historical, got.Historical); err != nil {
		return err
	}
	if err := check("outputBranchIsolated", planPolicy.OutputBranchIsolated, got.OutputBranchIsolated); err != nil {
		return err
	}
	if err := check("outputBranch", planPolicy.OutputBranch, got.OutputBranch); err != nil {
		return err
	}
	if err := check("egressEnabled", planPolicy.EgressEnabled, got.EgressEnabled); err != nil {
		return err
	}
	if err := check("statsEnabled", planPolicy.StatsEnabled, got.StatsEnabled); err != nil {
		return err
	}
	if err := check("dedupMode", planPolicy.DedupMode, got.DedupMode); err != nil {
		return err
	}
	if err := check("downstreamEnabled", planPolicy.DownstreamEnabled, got.DownstreamEnabled); err != nil {
		return err
	}
	if err := check("pipelineStateMutationsEnabled", planPolicy.PipelineStateMutationsEnabled, got.PipelineStateMutationsEnabled); err != nil {
		return err
	}
	return nil
}

// The immutable execution-request bindings live in internal/execution;
// these aliases keep the durable job-record shape and existing callers
// stable.
const inputBindingsVersion = execution.BindingsVersion

type inputBinding = execution.Binding

// inputLeaves walks an input declaration and returns its repo-scoped
// leaves in declaration order (see internal/execution.InputLeaves).
func inputLeaves(in *client.Input) []execution.Leaf { return execution.InputLeaves(in) }

// bindingLabel names a binding in diagnostics.
func bindingLabel(b inputBinding) string { return execution.BindingLabel(b) }

// bindInputs builds explicit bindings for every input leaf from a pairing
// of commits (see internal/execution.BindInputs).
func bindInputs(in *client.Input, heads []client.Commit) []inputBinding {
	return execution.BindInputs(in, heads)
}

// newJobID builds a job's unique id: <node>-<hex> (kept byte-identical
// to the historical format).
func newJobID(node string) string { return newID(node, "") }

// jobImageRef is the image reference a job record carries alongside its
// digest: the transform's declared tag, verbatim. An empty value means the
// execution backend's default image and stays empty — the record must not
// invent a reference the pipeline never declared. jobExecutionImage is the
// same reference resolved to the backend default for digest lookup.
func jobImageRef(tr *client.Transform) string {
	if tr == nil {
		return ""
	}
	return tr.Image
}

// jobExecutionImage resolves an empty transform image to the container
// backend's default ("alpine"), matching every container launch path.
func jobExecutionImage(tr *client.Transform) string {
	if tr == nil || tr.Image == "" {
		return "alpine"
	}
	return tr.Image
}

// newJobRec builds a job's initial record: the queued state, the input
// pairing it consumed, and the pipeline-version snapshots. The input
// snapshot is copied verbatim — including the lazy-input flag — so a
// downstream job records the same lazy semantics its pipeline declared,
// surviving the output-repo hop of a pipeline chain. The record flips to
// running when the per-pipeline gate hands the job its slot (runJob and
// the service/spout runners); until then the job is queued, visible, and
// cancellable.
//
// Every new record carries explicit per-input-side bindings (version 1)
// built from the pairing heads at job creation. Bindings preserve the
// watched branch identity independently of each commit's original branch,
// including nested cross/join/group/union sides, so dispatch/restart/replay
// can reconstruct the exact frozen request.
func newJobRec(pl pipelineRec, heads []client.Commit, id string) *jobRec {
	rec, _ := newJobRecForMode(pl, heads, id, execution.ModeNormal, jobPlanOptions{})
	return rec
}

// requestBindings returns the record's frozen per-side bindings through
// internal/execution. Versioned records validate their explicit bindings;
// legacy records use the documented compatibility path matching frozen
// InputCommits by each commit's original repo/branch.
func (d *daemon) requestBindings(rec *jobRec) ([]inputBinding, error) {
	return jobrecord.ExecutionRequest(rec).ResolveBindings(d.store)
}

// requestHeads materializes a job's persisted execution request into the
// per-binding commits dispatch consumes through internal/execution.
func (d *daemon) requestHeads(rec *jobRec) ([]client.Commit, error) {
	return jobrecord.ExecutionRequest(rec).Heads(d.store)
}

func computeJobExecutionIdentity(pl pipelineRec, rec *jobRec) client.ExecutionIdentity {
	return datumplan.Identity(pl.Pipeline, pl.Version, pl.SpecCommit, rec)
}
