package backfill

import (
	"fmt"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/execution"
)

// Input-resolution policy values (mirroring client constants so planner,
// CLI, and record schemas share one vocabulary).
const (
	InputPolicyOriginal = client.BackfillInputPolicyOriginal
	InputPolicyExplicit = client.BackfillInputPolicyExplicit
	InputPolicyCurrent  = client.BackfillInputPolicyCurrent
	InputPolicyAsOf     = client.BackfillInputPolicyAsOf
)

// CommitResolver inspects one commit by immutable id. *client.Client and the
// daemon's planning client implement it.
type CommitResolver interface {
	InspectCommit(id string) (client.Commit, error)
}

// HistoryClient returns durable historical job binding evidence for a
// pipeline/revision pair. It must read job records only, never current
// branch heads. *client.Client and the daemon planning client implement it.
type HistoryClient interface {
	BackfillJobBindings(pipeline, commit string) ([]client.BackfillHistoricalJob, error)
}

// SnapshotClient returns a pipeline's frozen execution snapshot for plan
// previews and acceptance. *client.Client and the daemon planning client
// implement it.
type SnapshotClient interface {
	BackfillPipelineSnapshot(name, destinationBranch string) (client.BackfillPipelineSnapshot, error)
}

// InputPairingError is the structured reason a backfill plan or acceptance
// cannot establish complete historical input pairing for a planned job.
// Missing lists the unresolved input sides in deterministic leaf order.
type InputPairingError struct {
	Pipeline string   `json:"pipeline"`
	Revision string   `json:"revision"`
	Branch   string   `json:"branch"`
	Policy   string   `json:"policy"`
	Missing  []string `json:"missing"`
	Reason   string   `json:"reason"`
}

func (e *InputPairingError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "backfill input pairing incomplete: pipeline %q revision %s@%s policy %s: %s",
		e.Pipeline, e.Revision, e.Branch, e.Policy, e.Reason)
	if len(e.Missing) > 0 {
		b.WriteString("; unresolved input sides: ")
		b.WriteString(strings.Join(e.Missing, ", "))
	}
	return b.String()
}

func normalizeInputPolicy(p string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", InputPolicyOriginal:
		return InputPolicyOriginal, nil
	case InputPolicyExplicit:
		return InputPolicyExplicit, nil
	case InputPolicyCurrent:
		return "", fmt.Errorf("invalid input policy %q: policy %q is reserved but not implemented yet (use %s or %s)", p, InputPolicyCurrent, InputPolicyOriginal, InputPolicyExplicit)
	case InputPolicyAsOf:
		return "", fmt.Errorf("invalid input policy %q: policy %q is reserved but not implemented yet (use %s or %s)", p, InputPolicyAsOf, InputPolicyOriginal, InputPolicyExplicit)
	default:
		return "", fmt.Errorf("invalid input policy %q (use %s or %s)", p, InputPolicyOriginal, InputPolicyExplicit)
	}
}

func explicitBindingKey(repo, branch string) string {
	return strings.TrimSpace(repo) + "\x00" + strings.TrimSpace(branch)
}

func normalizeExplicitBinding(b client.BackfillInputBinding) (client.BackfillInputBinding, error) {
	b.Repo = strings.TrimSpace(b.Repo)
	b.Branch = strings.TrimSpace(b.Branch)
	if b.Branch == "" {
		b.Branch = DefaultBranch
	}
	b.Commit = strings.TrimSpace(b.Commit)
	b.Key = strings.TrimSpace(b.Key)
	b.Name = strings.TrimSpace(b.Name)
	b.Source = "explicit"
	if b.Repo == "" {
		return b, fmt.Errorf("explicit input binding requires repo")
	}
	if !validBranch(b.Branch) {
		return b, fmt.Errorf("explicit input binding %s@%s has invalid branch %q", b.Repo, b.Branch, b.Branch)
	}
	if b.Commit == "" {
		return b, fmt.Errorf("explicit input binding %s@%s requires commit", b.Repo, b.Branch)
	}
	return b, nil
}

// normalizeExplicitBindings validates the caller-supplied explicit input
// revisions: required fields, duplicate detection, and (when the client can
// inspect commits) existence/repo/finished status. It returns the bindings
// indexed by repo@branch.
func normalizeExplicitBindings(c Client, raw []client.BackfillInputBinding) (map[string]client.BackfillInputBinding, error) {
	if len(raw) == 0 {
		return map[string]client.BackfillInputBinding{}, nil
	}
	resolver, hasResolver := c.(CommitResolver)
	out := make(map[string]client.BackfillInputBinding, len(raw))
	for _, r := range raw {
		b, err := normalizeExplicitBinding(r)
		if err != nil {
			return nil, fmt.Errorf("backfill plan: %w", err)
		}
		key := explicitBindingKey(b.Repo, b.Branch)
		if prev, dup := out[key]; dup && prev.Commit != b.Commit {
			return nil, fmt.Errorf("backfill plan: conflicting explicit input bindings for %s@%s: %s and %s", b.Repo, b.Branch, prev.Commit, b.Commit)
		}
		out[key] = b
	}
	if !hasResolver {
		return nil, fmt.Errorf("backfill plan: explicit input policy requires commit inspection to validate supplied revisions, but the client does not support it")
	}
	for _, b := range out {
		cm, err := resolver.InspectCommit(b.Commit)
		if err != nil {
			return nil, fmt.Errorf("backfill plan: explicit input binding %s@%s commit %s: %w", b.Repo, b.Branch, b.Commit, err)
		}
		if cm.Repo != "" && cm.Repo != b.Repo {
			return nil, fmt.Errorf("backfill plan: explicit input binding %s@%s commit %s belongs to repository %q", b.Repo, b.Branch, b.Commit, cm.Repo)
		}
		if !cm.Finished {
			return nil, fmt.Errorf("backfill plan: explicit input binding %s@%s commit %s is not finished", b.Repo, b.Branch, b.Commit)
		}
	}
	return out, nil
}

func bindingMatchesLeaf(b client.BackfillInputBinding, l execution.Leaf) bool {
	if len(b.Path) > 0 || len(l.Path) > 0 {
		if fmt.Sprint(b.Path) == fmt.Sprint(l.Path) {
			return true
		}
	}
	if b.Key != "" && l.Key != "" && b.Key == l.Key {
		return true
	}
	return false
}

func leafLabel(l execution.Leaf) string {
	key := l.Key
	if key == "" {
		key = l.Input.Repo
	}
	return fmt.Sprintf("%s (%s@%s)", key, l.Input.Repo, client.InputBranch(l.Input))
}

func historicalJobRank(j client.BackfillHistoricalJob) (int, string) {
	// Prefer ordinary live jobs (not backfill/replay derivations), then the
	// newest recorded attempt; ties break deterministically by id.
	kind := 2
	if j.BackfillID == "" && j.ReplayOf == "" {
		kind = 0
	} else if j.BackfillID == "" {
		kind = 1
	}
	ts := j.Finished
	if ts == "" {
		ts = j.Started
	}
	return kind, ts
}

func pickHistoricalCandidate(sourceRepo, revision, branch string, leaves []execution.Leaf, jobs []client.BackfillHistoricalJob) (client.BackfillHistoricalJob, []client.BackfillInputBinding, []string) {
	type candidate struct {
		job      client.BackfillHistoricalJob
		bindings []client.BackfillInputBinding
		missing  []string
		kind     int
		ts       string
	}
	cands := make([]candidate, 0, len(jobs))
	for _, j := range jobs {
		c := candidate{job: j, bindings: make([]client.BackfillInputBinding, len(leaves))}
		for i, l := range leaves {
			b := client.BackfillInputBinding{
				Path:   append([]int{}, l.Path...),
				Key:    l.Key,
				Name:   l.Name,
				Repo:   l.Input.Repo,
				Branch: client.InputBranch(l.Input),
			}
			selected := l.Input.Repo == sourceRepo && client.InputBranch(l.Input) == branch
			var found *client.BackfillInputBinding
			for k := range j.InputBindings {
				jb := j.InputBindings[k]
				if !bindingMatchesLeaf(jb, l) {
					continue
				}
				if jb.Repo != "" && jb.Repo != l.Input.Repo {
					continue
				}
				if jb.Branch != "" && jb.Branch != client.InputBranch(l.Input) {
					continue
				}
				found = &j.InputBindings[k]
				break
			}
			if found == nil || found.Commit == "" {
				c.missing = append(c.missing, leafLabel(l))
			} else if selected && found.Commit != revision {
				// A historical job that consumed a different commit on the
				// selected side is not a valid original pairing.
				c.missing = append(c.missing, leafLabel(l))
			} else {
				b.Commit = found.Commit
				b.Source = "historical"
			}
			c.bindings[i] = b
		}
		c.kind, c.ts = historicalJobRank(j)
		cands = append(cands, c)
	}
	if len(cands) == 0 {
		return client.BackfillHistoricalJob{}, nil, nil
	}
	// Prefer a complete candidate over any incomplete one; among complete
	// candidates prefer ordinary jobs and then newest timestamp; ties by id.
	sort.SliceStable(cands, func(i, j int) bool {
		ci, cj := cands[i], cands[j]
		if (len(ci.missing) == 0) != (len(cj.missing) == 0) {
			return len(ci.missing) == 0
		}
		if ci.kind != cj.kind {
			return ci.kind < cj.kind
		}
		if ci.ts != cj.ts {
			return ci.ts > cj.ts
		}
		return ci.job.ID < cj.job.ID
	})
	return cands[0].job, cands[0].bindings, cands[0].missing
}

// ResolveInputBindings resolves complete per-leaf input bindings for one
// planned item using policy. Every returned binding has a non-empty commit:
// an unresolved side is a structured InputPairingError, never a silently
// empty binding that would make the job process zero datums.
func ResolveInputBindings(c Client, policy, pipelineName string, input *client.Input, sourceRepo, branch, revision string, explicitMap map[string]client.BackfillInputBinding) ([]client.BackfillInputBinding, error) {
	if input == nil {
		return nil, &InputPairingError{Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy, Reason: "pipeline has no input declaration"}
	}
	leaves := execution.InputLeaves(input)
	if len(leaves) == 0 {
		return nil, &InputPairingError{Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy, Reason: "pipeline input declaration has no repo-scoped input leaves"}
	}
	bindings := make([]client.BackfillInputBinding, len(leaves))
	selected := make([]bool, len(leaves))
	selectedCount := 0
	for i, l := range leaves {
		r := client.InputBranch(l.Input)
		b := client.BackfillInputBinding{
			Path:   append([]int{}, l.Path...),
			Key:    l.Key,
			Name:   l.Name,
			Repo:   l.Input.Repo,
			Branch: r,
		}
		if l.Input.Repo == sourceRepo && r == branch {
			b.Commit = revision
			b.Source = "selected"
			selected[i] = true
			selectedCount++
		}
		bindings[i] = b
	}
	if selectedCount == 0 {
		return nil, &InputPairingError{
			Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
			Reason: fmt.Sprintf("revision %s@%s is not part of pipeline %q input", revision, branch, pipelineName),
		}
	}

	var missing []string
	switch policy {
	case InputPolicyExplicit:
		for i, l := range leaves {
			key := explicitBindingKey(l.Input.Repo, client.InputBranch(l.Input))
			eb, ok := explicitMap[key]
			if selected[i] {
				if ok && eb.Commit != revision {
					return nil, &InputPairingError{
						Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
						Reason: fmt.Sprintf("explicit input binding %s@%s=%s conflicts with selected revision %s", eb.Repo, eb.Branch, eb.Commit, revision),
					}
				}
				continue
			}
			if !ok {
				missing = append(missing, leafLabel(l))
				continue
			}
			bindings[i].Commit = eb.Commit
			bindings[i].Source = "explicit"
		}
		if len(missing) > 0 {
			return nil, &InputPairingError{
				Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
				Missing: missing,
				Reason:  fmt.Sprintf("explicit input policy requires a revision for every non-selected input side of pipeline %q (supply inputBindings entries keyed by repo and updated branch)", pipelineName),
			}
		}
	case InputPolicyOriginal:
		needsHistory := false
		for i := range leaves {
			if !selected[i] {
				needsHistory = true
				break
			}
		}
		if needsHistory {
			hc, ok := c.(HistoryClient)
			if !ok {
				return nil, &InputPairingError{
					Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
					Missing: leafLabelsForLeaves(leaves, selected),
					Reason:  "historical job binding lookup is unavailable through this client; use explicit input policy and supply every non-selected input revision",
				}
			}
			jobs, err := hc.BackfillJobBindings(pipelineName, revision)
			if err != nil {
				return nil, fmt.Errorf("backfill input pairing: pipeline %q revision %s@%s: query historical job bindings: %w", pipelineName, revision, branch, err)
			}
			job, cand, candMissing := pickHistoricalCandidate(sourceRepo, revision, branch, leaves, jobs)
			if len(jobs) == 0 {
				return nil, &InputPairingError{
					Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
					Missing: leafLabelsForLeaves(leaves, selected),
					Reason:  fmt.Sprintf("no historical job for pipeline %q consumes selected revision %s; complete historical pairing cannot be established (use explicit input policy and supply every non-selected input revision)", pipelineName, revision),
				}
			}
			if len(candMissing) > 0 {
				return nil, &InputPairingError{
					Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
					Missing: candMissing,
					Reason:  fmt.Sprintf("historical job %s for pipeline %q left input side(s) unresolved; complete historical pairing cannot be established (use explicit input policy and supply every non-selected input revision)", job.ID, pipelineName),
				}
			}
			for i, l := range leaves {
				if !selected[i] {
					if cand[i].Commit == "" {
						return nil, &InputPairingError{Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy, Missing: []string{leafLabel(l)}, Reason: fmt.Sprintf("historical job %s has no revision for input side %s", job.ID, leafLabel(l))}
					}
					bindings[i].Commit = cand[i].Commit
					bindings[i].Source = "historical"
					continue
				}
				if cand[i].Commit != "" && cand[i].Commit != revision {
					return nil, &InputPairingError{
						Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
						Reason: fmt.Sprintf("historical job %s consumes %s on selected side %s instead of selected revision %s", job.ID, cand[i].Commit, leafLabel(l), revision),
					}
				}
			}
		}
	default:
		return nil, fmt.Errorf("backfill input pairing: pipeline %q: unsupported input policy %q", pipelineName, policy)
	}

	// Final completeness and commit validation. No binding may remain empty;
	// otherwise dispatch would run against a silently missing input side.
	for i, l := range leaves {
		if bindings[i].Commit == "" {
			missing = append(missing, leafLabel(l))
		}
	}
	if len(missing) > 0 {
		return nil, &InputPairingError{
			Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
			Missing: missing,
			Reason:  fmt.Sprintf("complete historical input pairing for pipeline %q requires a finished revision for every input side", pipelineName),
		}
	}
	if resolver, ok := c.(CommitResolver); ok {
		for i, l := range leaves {
			b := bindings[i]
			cm, err := resolver.InspectCommit(b.Commit)
			if err != nil {
				return nil, &InputPairingError{
					Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
					Missing: []string{leafLabel(l)},
					Reason:  fmt.Sprintf("input side %s revision %s is unavailable: %v", leafLabel(l), b.Commit, err),
				}
			}
			if b.Repo != "" && cm.Repo != "" && cm.Repo != b.Repo {
				return nil, &InputPairingError{
					Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
					Missing: []string{leafLabel(l)},
					Reason:  fmt.Sprintf("input side %s revision %s belongs to repository %q, want %q", leafLabel(l), b.Commit, cm.Repo, b.Repo),
				}
			}
			if !cm.Finished {
				return nil, &InputPairingError{
					Pipeline: pipelineName, Revision: revision, Branch: branch, Policy: policy,
					Missing: []string{leafLabel(l)},
					Reason:  fmt.Sprintf("input side %s revision %s is not finished", leafLabel(l), b.Commit),
				}
			}
		}
	}
	return bindings, nil
}

func leafLabelsForLeaves(leaves []execution.Leaf, selected []bool) []string {
	var out []string
	for i, l := range leaves {
		if !selected[i] {
			out = append(out, leafLabel(l))
		}
	}
	return out
}

// snapshotFromInfo builds a frozen pipeline snapshot from listed pipeline
// metadata when the client cannot supply a richer daemon snapshot. It still
// freezes the full listed specification, version, output branch, resources,
// and historical side-effect policy; unavailable provenance fields stay
// explicitly empty/unknown rather than being fabricated.
func snapshotFromInfo(p client.PipelineInfo, destination string) client.BackfillPipelineSnapshot {
	normal := p.OutputBranch
	if normal == "" {
		normal = DefaultBranch
	}
	pl := client.Pipeline{
		Name:         p.Name,
		Description:  p.Description,
		Transform:    p.Transform,
		Input:        p.Input,
		Parallelism:  p.Parallelism,
		ChunkSpec:    p.ChunkSpec,
		MaxQueueSize: p.MaxQueueSize,
		Autoscaling:  p.Autoscaling,
		Standby:      p.Standby,
		OutputBranch: p.OutputBranch,
		Reprocess:    p.Reprocess,
		EnableStats:  p.EnableStats,
		Spout:        p.Spout,
		Service:      p.Service,
		Egress:       p.Egress,
		Placement:    p.Placement,
		Requires:     p.Requires,
	}
	snap := client.BackfillPipelineSnapshot{
		Name:         p.Name,
		Version:      p.Version,
		Pipeline:     pl,
		OutputBranch: normal,
		SideEffects:  client.HistoricalSideEffectPolicy(destination),
	}
	if p.Transform != nil {
		snap.ResourceRequests = p.Transform.ResourceRequests
		snap.ResourceLimits = p.Transform.ResourceLimits
	}
	return snap
}

// normalizePipelineSnapshot fills derived defaults and validates that the
// frozen snapshot is a complete, self-contained pipeline specification.
func normalizePipelineSnapshot(snap *client.BackfillPipelineSnapshot, info client.PipelineInfo, destination string) error {
	if snap.Name == "" {
		snap.Name = info.Name
	}
	if snap.Name == "" {
		return fmt.Errorf("frozen pipeline snapshot has no name")
	}
	if snap.Pipeline.Name == "" {
		snap.Pipeline.Name = snap.Name
	}
	if snap.Version == 0 {
		snap.Version = info.Version
	}
	// Merge any omitted specification fields from the listed pipeline so a
	// partial snapshot can never dispatch with an empty transform/input.
	if snap.Pipeline.Transform == nil {
		snap.Pipeline.Transform = info.Transform
	}
	if snap.Pipeline.Input == nil {
		snap.Pipeline.Input = info.Input
	}
	if snap.Pipeline.OutputBranch == "" {
		snap.Pipeline.OutputBranch = info.OutputBranch
	}
	if snap.Pipeline.Parallelism == nil {
		snap.Pipeline.Parallelism = info.Parallelism
	}
	if snap.Pipeline.ChunkSpec == nil {
		snap.Pipeline.ChunkSpec = info.ChunkSpec
	}
	if snap.Pipeline.MaxQueueSize == 0 {
		snap.Pipeline.MaxQueueSize = info.MaxQueueSize
	}
	if snap.Pipeline.Placement == "" {
		snap.Pipeline.Placement = info.Placement
	}
	if snap.OutputBranch == "" {
		snap.OutputBranch = snap.Pipeline.OutputBranch
	}
	if snap.OutputBranch == "" {
		snap.OutputBranch = DefaultBranch
	}
	if snap.ResourceRequests == nil && snap.Pipeline.Transform != nil {
		snap.ResourceRequests = snap.Pipeline.Transform.ResourceRequests
	}
	if snap.ResourceLimits == nil && snap.Pipeline.Transform != nil {
		snap.ResourceLimits = snap.Pipeline.Transform.ResourceLimits
	}
	if snap.SideEffects.Version == 0 {
		snap.SideEffects = client.HistoricalSideEffectPolicy(destination)
	}
	if snap.Pipeline.Input == nil {
		return fmt.Errorf("frozen pipeline snapshot has no input declaration")
	}
	return nil
}

func clonePipelineSnapshot(s client.BackfillPipelineSnapshot) client.BackfillPipelineSnapshot {
	out := s
	out.ImageDigest = cloneStringPtr(s.ImageDigest)
	return out
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
