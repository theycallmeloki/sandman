package main

// Frozen backfill execution planning and historical input-binding evidence.
//
// A schema-version-2 backfill item carries a complete immutable execution
// plan captured at acceptance: pipeline version, specification commit, image
// digest, complete per-leaf input bindings/policy, the full pipeline
// specification (transform, inputs, resources, output branch), and the
// historical side-effect policy. Dispatch builds its job record from that
// frozen plan instead of reloading the mutable current pipeline definition.
//
// Legacy records without frozen fields are migrated at dispatch under the
// original input policy when complete bindings can be reconstructed from a
// historical job; otherwise the item fails with an explicit reconstruction
// limitation rather than silently running against empty input sides.

import (
	"fmt"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/execution"
	jobindex "sandman/internal/jobs/index"
	"sandman/internal/runner"
)

// InspectCommit implements backfill.CommitResolver for daemon-side planning.
func (c daemonBackfillClient) InspectCommit(id string) (client.Commit, error) {
	return c.d.store.InspectCommit(id)
}

// BackfillPipelineSnapshot implements backfill.SnapshotClient for daemon-side
// planning by reading the authoritative pipeline record and resolving the
// immutable image digest when the execution backend supports it.
func (c daemonBackfillClient) BackfillPipelineSnapshot(name, destinationBranch string) (client.BackfillPipelineSnapshot, error) {
	return c.d.freezeBackfillPipeline(name, destinationBranch)
}

// BackfillJobBindings implements backfill.HistoryClient for daemon-side
// original input resolution. It reads durable job records only.
func (c daemonBackfillClient) BackfillJobBindings(pipeline, commit string) ([]client.BackfillHistoricalJob, error) {
	return c.d.backfillHistoricalJobs(pipeline, commit)
}

// freezeBackfillPipeline captures one pipeline's immutable execution snapshot
// for a backfill destination branch.
func (d *daemon) freezeBackfillPipeline(name, destinationBranch string) (client.BackfillPipelineSnapshot, error) {
	if strings.TrimSpace(name) == "" {
		return client.BackfillPipelineSnapshot{}, fmt.Errorf("pipeline name is required")
	}
	rec, err := d.loadPipeline(name)
	if err != nil {
		return client.BackfillPipelineSnapshot{}, fmt.Errorf("pipeline %q unavailable: %w", name, err)
	}
	dest := strings.TrimSpace(destinationBranch)
	if dest == "" {
		dest = backfill.DefaultDestinationBranch
	}
	normal := rec.Pipeline.OutputBranch
	if normal == "" {
		normal = defaultBranch
	}
	snap := client.BackfillPipelineSnapshot{
		Name:         rec.Pipeline.Name,
		Version:      rec.Version,
		SpecCommit:   rec.SpecCommit,
		Pipeline:     rec.Pipeline,
		OutputBranch: normal,
		SideEffects:  client.HistoricalSideEffectPolicy(dest),
	}
	if rec.Pipeline.Transform != nil {
		snap.ResourceRequests = cloneResourceRequests(rec.Pipeline.Transform.ResourceRequests)
		snap.ResourceLimits = cloneResourceLimits(rec.Pipeline.Transform.ResourceLimits)
	}
	// Resolve the immutable digest when the execution backend can. A nil
	// digest remains the explicit unknown state; never fabricate one.
	if d.runner != nil {
		if resolver, ok := d.runner.(runner.ImageDigester); ok {
			image := jobExecutionImage(rec.Pipeline.Transform)
			if digest, derr := resolver.ImageDigest(image); derr == nil && strings.TrimSpace(digest) != "" {
				v := strings.TrimSpace(digest)
				snap.ImageDigest = &v
			}
		}
	}
	return snapCopy(snap), nil
}

func cloneResourceRequests(in *client.ResourceRequests) *client.ResourceRequests {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneResourceLimits(in *client.ResourceLimits) *client.ResourceLimits {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

// snapCopy returns a deep-enough copy of a pipeline snapshot so mutating a
// dispatched job's pipeline record cannot rewrite the frozen record.
func snapCopy(in client.BackfillPipelineSnapshot) client.BackfillPipelineSnapshot {
	out := in
	out.ImageDigest = cloneStringValue(in.ImageDigest)
	out.ResourceRequests = cloneResourceRequests(in.ResourceRequests)
	out.ResourceLimits = cloneResourceLimits(in.ResourceLimits)
	return out
}

func cloneStringValue(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// backfillHistoricalJobs returns durable binding evidence for historical jobs
// of a pipeline that consumed commit. Every job record's explicit per-leaf
// bindings are returned; legacy job records (binding version 0) go through
// the documented legacy reconstruction path against the immutable input
// commits (never current branch heads).
func (d *daemon) backfillHistoricalJobs(pipeline, commit string) ([]client.BackfillHistoricalJob, error) {
	pipeline = strings.TrimSpace(pipeline)
	commit = strings.TrimSpace(commit)
	if pipeline == "" || commit == "" {
		return nil, fmt.Errorf("backfill job bindings: pipeline and commit are required")
	}
	page, err := d.jobIndex().List(jobindex.Query{Pipeline: pipeline, InputCommits: []string{commit}, Full: true})
	if err != nil {
		return nil, err
	}
	out := make([]client.BackfillHistoricalJob, 0, len(page.Jobs))
	for _, j := range page.Jobs {
		rec, err := d.loadJobRec(j.ID)
		if err != nil {
			continue
		}
		bindings := make([]client.BackfillInputBinding, 0)
		if rec.Input != nil {
			var resolved []inputBinding
			if rec.InputBindingVersion > 0 || len(rec.InputBindings) > 0 {
				if err := execution.ValidateBindings(rec.Input, rec.InputBindings); err == nil {
					resolved = rec.InputBindings
				}
			} else {
				if legacy, lerr := execution.LegacyBindings(rec.Input, rec.InputCommits, d.store); lerr == nil {
					resolved = legacy
				}
			}
			for _, b := range resolved {
				bindings = append(bindings, client.BackfillInputBinding{
					Path:   append([]int{}, b.Path...),
					Key:    b.Key,
					Name:   b.Name,
					Repo:   b.Repo,
					Branch: b.Branch,
					Commit: b.Commit,
				})
			}
		}
		out = append(out, client.BackfillHistoricalJob{
			ID:            rec.ID,
			Pipeline:      rec.Pipeline,
			State:         rec.State,
			Started:       rec.Started,
			Finished:      rec.Finished,
			BackfillID:    rec.BackfillID,
			ReplayOf:      rec.ReplayOf,
			InputCommits:  append([]string(nil), rec.InputCommits...),
			InputBindings: bindings,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		si, sj := out[i].Started, out[j].Started
		if si != sj {
			return si > sj
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func backfillBindingsToExecution(in []client.BackfillInputBinding) []execution.Binding {
	out := make([]execution.Binding, len(in))
	for i, b := range in {
		out[i] = execution.Binding{
			Path:   append([]int{}, b.Path...),
			Key:    b.Key,
			Name:   b.Name,
			Repo:   b.Repo,
			Branch: b.Branch,
			Commit: b.Commit,
		}
	}
	return out
}

// orderBindingsForLeaves validates a frozen binding set against the pipeline
// input shape and returns the bindings in recursive leaf order (the order
// the execution request materializes heads in).
func orderBindingsForLeaves(input *client.Input, raw []client.BackfillInputBinding) ([]client.BackfillInputBinding, error) {
	if input == nil {
		return nil, fmt.Errorf("pipeline has no input declaration")
	}
	ex := backfillBindingsToExecution(raw)
	if err := execution.ValidateBindings(input, ex); err != nil {
		return nil, err
	}
	leaves := execution.InputLeaves(input)
	byPath := make(map[string]execution.Binding, len(ex))
	for _, b := range ex {
		byPath[fmt.Sprint(b.Path)] = b
	}
	out := make([]client.BackfillInputBinding, len(leaves))
	for i, l := range leaves {
		b, ok := byPath[fmt.Sprint(l.Path)]
		if !ok {
			return nil, fmt.Errorf("missing input binding for input side %s", l.Key)
		}
		if b.Commit == "" {
			return nil, fmt.Errorf("unresolved input binding for input side %s (%s@%s): complete historical input pairing requires a revision", l.Key, l.Input.Repo, client.InputBranch(l.Input))
		}
		out[i] = client.BackfillInputBinding{
			Path:   append([]int{}, b.Path...),
			Key:    b.Key,
			Name:   b.Name,
			Repo:   b.Repo,
			Branch: b.Branch,
			Commit: b.Commit,
			Source: rawSourceFor(raw, b),
		}
	}
	return out, nil
}

func rawSourceFor(raw []client.BackfillInputBinding, b execution.Binding) string {
	for _, r := range raw {
		if fmt.Sprint(r.Path) == fmt.Sprint(b.Path) && r.Commit == b.Commit && r.Repo == b.Repo && r.Branch == b.Branch {
			return r.Source
		}
	}
	return ""
}

func backfillItemHasAnyFrozenFields(it client.BackfillItem) bool {
	return it.FrozenPipeline != nil || len(it.InputBindings) > 0 || it.PipelineVersion != 0 || it.SpecCommit != "" || it.ImageDigest != nil || it.InputPolicy != ""
}

// validateFrozenBackfillItem validates a schema-version-2 item's frozen plan
// and returns the normalized snapshot/bindings in leaf order. Missing or
// inconsistent frozen fields are rejected explicitly: dispatch never falls
// back to the mutable current pipeline definition when a plan is present but
// incomplete.
func validateFrozenBackfillItem(rec *client.BackfillRecord, it client.BackfillItem) (client.BackfillPipelineSnapshot, []client.BackfillInputBinding, error) {
	if it.FrozenPipeline == nil {
		return client.BackfillPipelineSnapshot{}, nil, fmt.Errorf("frozen execution plan is missing pipeline snapshot")
	}
	snap := snapCopy(*it.FrozenPipeline)
	if snap.Name == "" || snap.Name != it.Pipeline {
		return snap, nil, fmt.Errorf("frozen execution plan pipeline snapshot name %q does not match item pipeline %q", snap.Name, it.Pipeline)
	}
	if snap.Version <= 0 {
		return snap, nil, fmt.Errorf("frozen execution plan is missing pipeline version")
	}
	if it.PipelineVersion != 0 && it.PipelineVersion != snap.Version {
		return snap, nil, fmt.Errorf("frozen execution plan pipeline version %d does not match snapshot version %d", it.PipelineVersion, snap.Version)
	}
	if it.SpecCommit != "" && snap.SpecCommit != "" && it.SpecCommit != snap.SpecCommit {
		return snap, nil, fmt.Errorf("frozen execution plan spec commit %q does not match snapshot spec commit %q", it.SpecCommit, snap.SpecCommit)
	}
	if snap.Pipeline.Name == "" {
		snap.Pipeline.Name = snap.Name
	}
	if snap.Pipeline.Name != it.Pipeline {
		return snap, nil, fmt.Errorf("frozen execution plan pipeline spec name %q does not match item pipeline %q", snap.Pipeline.Name, it.Pipeline)
	}
	if snap.Pipeline.Input == nil {
		return snap, nil, fmt.Errorf("frozen execution plan is missing pipeline input specification")
	}
	if snap.Pipeline.Transform == nil {
		return snap, nil, fmt.Errorf("frozen execution plan is missing pipeline transform specification")
	}
	if snap.SideEffects.Version == 0 {
		return snap, nil, fmt.Errorf("frozen execution plan is missing side-effect policy")
	}
	dest := firstNonEmpty(strings.TrimSpace(it.DestinationBranch), strings.TrimSpace(rec.DestinationBranch), backfill.DefaultDestinationBranch)
	if snap.OutputBranch == "" {
		snap.OutputBranch = snap.Pipeline.OutputBranch
	}
	if snap.OutputBranch == "" {
		snap.OutputBranch = defaultBranch
	}
	if err := validateHistoricalPolicyForOutput(snap.SideEffects, dest, snap.OutputBranch); err != nil {
		return snap, nil, fmt.Errorf("frozen execution plan side-effect policy: %w", err)
	}
	if len(it.InputBindings) == 0 {
		return snap, nil, fmt.Errorf("frozen execution plan is missing input bindings")
	}
	if it.InputPolicy != "" && it.InputPolicy != client.BackfillInputPolicyOriginal && it.InputPolicy != client.BackfillInputPolicyExplicit {
		return snap, nil, fmt.Errorf("frozen execution plan has unsupported input policy %q", it.InputPolicy)
	}
	ordered, err := orderBindingsForLeaves(snap.Pipeline.Input, it.InputBindings)
	if err != nil {
		return snap, nil, fmt.Errorf("frozen execution plan input bindings: %w", err)
	}
	selected := 0
	for _, b := range ordered {
		if b.Repo == rec.Repo && b.Branch == it.Branch {
			selected++
			if b.Commit != it.Revision {
				return snap, nil, fmt.Errorf("frozen execution plan binds selected side %s@%s to %s, want selected revision %s", b.Repo, b.Branch, b.Commit, it.Revision)
			}
		}
	}
	if selected == 0 {
		return snap, nil, fmt.Errorf("frozen execution plan has no binding for selected side %s@%s", rec.Repo, it.Branch)
	}
	if it.ImageDigest != nil && snap.ImageDigest != nil && *it.ImageDigest != *snap.ImageDigest {
		return snap, nil, fmt.Errorf("frozen execution plan image digest does not match snapshot")
	}
	if snap.ImageDigest == nil && it.ImageDigest != nil {
		snap.ImageDigest = cloneStringValue(it.ImageDigest)
	}
	return snap, ordered, nil
}

// backfillHeadsForBindings materializes a complete frozen binding set into
// per-leaf heads. Every binding must be non-empty, exist, belong to the
// watched repository, and be finished; no branch head is ever read.
func (d *daemon) backfillHeadsForBindings(rec *client.BackfillRecord, it client.BackfillItem, bindings []client.BackfillInputBinding) ([]client.Commit, error) {
	heads := make([]client.Commit, len(bindings))
	for i, b := range bindings {
		if b.Commit == "" {
			return nil, fmt.Errorf("unresolved input binding %s for %s@%s", b.Key, b.Repo, b.Branch)
		}
		cm, err := d.store.LoadCommitByID(b.Commit)
		if err != nil {
			return nil, fmt.Errorf("input binding %s revision %s unavailable: %w", b.Key, b.Commit, err)
		}
		if b.Repo != "" && cm.Repo != b.Repo {
			return nil, fmt.Errorf("input binding %s revision %s belongs to repository %q, want %q", b.Key, b.Commit, cm.Repo, b.Repo)
		}
		if !cm.Finished {
			return nil, fmt.Errorf("input binding %s revision %s is not finished", b.Key, b.Commit)
		}
		repo := b.Repo
		if repo == "" {
			repo = cm.Repo
		}
		heads[i] = client.Commit{ID: cm.ID, Repo: repo, Branch: b.Branch}
	}
	return heads, nil
}

// migrateLegacyBackfillItem reconstructs a complete frozen plan for a legacy
// record item lacking frozen fields. Reconstruction uses the current pipeline
// snapshot at dispatch time only for the legacy format, resolves all input
// leaves under the original policy from durable historical job bindings, and
// returns an explicit limitation error when complete pairing cannot be
// established.
func (d *daemon) migrateLegacyBackfillItem(rec *client.BackfillRecord, it client.BackfillItem) (client.BackfillPipelineSnapshot, []client.BackfillInputBinding, error) {
	dest := strings.TrimSpace(it.DestinationBranch)
	if dest == "" {
		dest = strings.TrimSpace(rec.DestinationBranch)
	}
	if dest == "" {
		dest = backfill.DefaultDestinationBranch
	}
	snap, err := d.freezeBackfillPipeline(it.Pipeline, dest)
	if err != nil {
		return client.BackfillPipelineSnapshot{}, nil, fmt.Errorf("legacy backfill record has no frozen execution plan and pipeline snapshot reconstruction failed: %w", err)
	}
	bindings, rerr := backfill.ResolveInputBindings(daemonBackfillClient{d: d}, backfill.InputPolicyOriginal, it.Pipeline, snap.Pipeline.Input, rec.Repo, it.Branch, it.Revision, nil)
	if rerr != nil {
		return client.BackfillPipelineSnapshot{}, nil, fmt.Errorf("legacy backfill record has no frozen execution plan and complete historical input pairing could not be reconstructed: %w; re-accept the backfill with an explicit input policy or inputBindings", rerr)
	}
	return snap, bindings, nil
}

// validateBackfillPlanFrozen rejects an acceptance plan whose planned jobs do
// not carry complete frozen execution fields. This is the acceptance-time
// validation guarantee: no new record is persisted with missing frozen
// version/spec/image/bindings/policy/resource fields.
func validateBackfillPlanFrozen(plan *backfill.Plan) error {
	for _, pj := range plan.PlannedJobs {
		if pj.FrozenPipeline == nil {
			return fmt.Errorf("backfill plan: pipeline %q revision %s@%s has no frozen pipeline snapshot", pj.Pipeline, pj.Revision, pj.Branch)
		}
		snap := pj.FrozenPipeline
		if snap.Name != pj.Pipeline {
			return fmt.Errorf("backfill plan: pipeline %q frozen snapshot name %q mismatch", pj.Pipeline, snap.Name)
		}
		if snap.Version <= 0 {
			return fmt.Errorf("backfill plan: pipeline %q has no frozen pipeline version", pj.Pipeline)
		}
		if snap.Pipeline.Input == nil {
			return fmt.Errorf("backfill plan: pipeline %q frozen snapshot missing input", pj.Pipeline)
		}
		if snap.Pipeline.Transform == nil {
			return fmt.Errorf("backfill plan: pipeline %q frozen snapshot missing transform", pj.Pipeline)
		}
		if snap.SideEffects.Version == 0 {
			return fmt.Errorf("backfill plan: pipeline %q frozen snapshot missing side-effect policy", pj.Pipeline)
		}
		dest := firstNonEmpty(strings.TrimSpace(plan.DestinationBranch), backfill.DefaultDestinationBranch)
		normal := snap.OutputBranch
		if normal == "" {
			normal = snap.Pipeline.OutputBranch
		}
		if normal == "" {
			normal = defaultBranch
		}
		if err := validateHistoricalPolicyForOutput(snap.SideEffects, dest, normal); err != nil {
			return fmt.Errorf("backfill plan: pipeline %q revision %s@%s: %w", pj.Pipeline, pj.Revision, pj.Branch, err)
		}
		if len(pj.InputBindings) == 0 {
			return fmt.Errorf("backfill plan: pipeline %q revision %s@%s has no frozen input bindings", pj.Pipeline, pj.Revision, pj.Branch)
		}
		if _, err := orderBindingsForLeaves(snap.Pipeline.Input, pj.InputBindings); err != nil {
			return fmt.Errorf("backfill plan: pipeline %q revision %s@%s: %w", pj.Pipeline, pj.Revision, pj.Branch, err)
		}
	}
	return nil
}

func cloneBackfillBindings(in []client.BackfillInputBinding) []client.BackfillInputBinding {
	if in == nil {
		return nil
	}
	out := make([]client.BackfillInputBinding, len(in))
	for i, b := range in {
		out[i] = b
		out[i].Path = append([]int{}, b.Path...)
	}
	return out
}

// buildBackfillRecordFromPlan constructs the durable accepted record from a
// validated plan, freezing each item's execution inputs at acceptance.
func buildBackfillRecordFromPlan(plan *backfill.Plan, id, nowAt string) *client.BackfillRecord {
	rec := &client.BackfillRecord{
		SchemaVersion:     backfillSchemaVersion,
		ID:                id,
		State:             client.BackfillStateRunning,
		Repo:              plan.Repo,
		Branches:          append([]string(nil), plan.Branches...),
		From:              plan.From,
		To:                plan.To,
		FailedOnly:        plan.FailedOnly,
		MaxConcurrency:    plan.MaxConcurrency,
		DownstreamPolicy:  plan.DownstreamPolicy,
		DestinationBranch: plan.DestinationBranch,
		FailurePolicy:     plan.FailurePolicy,
		InputPolicy:       plan.InputPolicy,
		CreatedAt:         nowAt,
		StartedAt:         nowAt,
		Items:             make([]client.BackfillItem, 0, len(plan.PlannedJobs)),
		Warnings:          append([]string(nil), plan.Warnings...),
	}
	bfPolicy := client.HistoricalSideEffectPolicy(plan.DestinationBranch)
	rec.SideEffects = &bfPolicy
	rec.Warnings = append(rec.Warnings,
		"historical execution: Sandman-managed output branch, external egress, statistics, dedup, downstream propagation and pipeline health are isolated; user transform commands can perform arbitrary external writes that Sandman cannot sandbox")
	frozenByName := map[string]client.BackfillPipelineSnapshot{}
	for _, pj := range plan.PlannedJobs {
		snap := snapCopy(*pj.FrozenPipeline)
		snap.SideEffects = bfPolicy
		frozenByName[pj.Pipeline] = snap
		rec.Items = append(rec.Items, client.BackfillItem{
			Pipeline:          pj.Pipeline,
			Revision:          pj.Revision,
			Branch:            pj.Branch,
			DestinationBranch: plan.DestinationBranch,
			State:             client.BackfillItemPending,
			Provenance:        []string{pj.Revision},
			InputPolicy:       pj.InputPolicy,
			InputBindings:     cloneBackfillBindings(pj.InputBindings),
			PipelineVersion:   snap.Version,
			SpecCommit:        snap.SpecCommit,
			ImageDigest:       cloneStringValue(snap.ImageDigest),
			FrozenPipeline:    &snap,
		})
	}
	frozenNames := make([]string, 0, len(frozenByName))
	for name := range frozenByName {
		frozenNames = append(frozenNames, name)
	}
	sort.Strings(frozenNames)
	for _, name := range frozenNames {
		rec.FrozenPipelines = append(rec.FrozenPipelines, snapCopy(frozenByName[name]))
	}
	if len(rec.Items) == 0 {
		rec.State = client.BackfillStateSucceeded
		rec.FinishedAt = nowAt
	}
	return rec
}
