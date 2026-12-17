// Package backfill plans historical revision backfills without mutating
// control-plane state.
//
// Planning is read-only: it derives direct pipeline impact from pipeline
// specs, downstream propagation from the static pipeline/repository graph
// built by internal/dag, and failed-revision eligibility from the bounded
// job query API. Execution, concurrency, progress, and cancellation are a
// separate follow-up; this package records the requested max concurrency and
// destination branch in the plan for that follow-up to consume.
package backfill

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/dag"
	"sandman/internal/execution"
)

// SchemaVersion is the version of the stable JSON plan document.
// Version 2 adds frozen per-job execution plans (pipeline version, spec
// commit, image digest, complete input bindings/policy, output branch,
// resources, and side-effect policy).
const SchemaVersion = 2

// Downstream propagation policies.
const (
	PolicyNone   = "none"
	PolicyDirect = "direct"
	PolicyAll    = "all"
)

// Failure policies for backfill execution.
const (
	// FailureContinue records a failed/killed revision and keeps dispatching
	// unrelated planned work (the default).
	FailureContinue = "continue"
	// FailureStop stops dispatching new work after the first failed/killed
	// revision; already-running work settles and remaining pending items are
	// skipped.
	FailureStop = "stop"
)

const (
	// DefaultBranch is the branch selected when --branch is omitted.
	DefaultBranch = "master"
	// DefaultDestinationBranch is recorded when no destination branch is requested.
	DefaultDestinationBranch = "backfill"
)

// Role values on affected pipelines.
const (
	RoleDirect     = "direct"
	RoleDownstream = "downstream"
)

// Client is the read-only subset of the control-plane client planning needs.
// Every method is a GET; planning cannot mutate the control plane.
type Client interface {
	CommitHistory(repo, branch string) ([]client.Commit, error)
	ListPipelines() ([]client.PipelineInfo, error)
	QueryJobs(q client.JobQuery) (client.JobPage, error)
}

// Request is a backfill planning request.
type Request struct {
	// Repo is the repository whose historical revisions are selected.
	Repo string
	// Branches are the branches to evaluate. Empty selects DefaultBranch.
	Branches []string
	// From is an optional inclusive commit-id start of the range. Empty
	// starts at the oldest revision in each branch's history.
	From string
	// To is an optional inclusive commit-id end of the range. Empty ends at
	// each branch's head.
	To string
	// FailedOnly keeps only revisions that have at least one failed job
	// consuming them (derived from bounded job queries).
	FailedOnly bool
	// MaxConcurrency is the requested execution concurrency (must be >= 1).
	// Planning records it; it does not limit anything during dry-run.
	MaxConcurrency int
	// Downstream is the downstream propagation policy: none, direct, or all.
	Downstream string
	// DestinationBranch is the branch the future execution would publish
	// to. Empty defaults to DefaultDestinationBranch. Planning never creates
	// or moves it.
	DestinationBranch string
	// FailurePolicy is how execution handles a failed or killed planned
	// revision: continue (default) or stop.
	FailurePolicy string
	// InputPolicy selects how non-selected input sides are resolved:
	// original (default) reconstructs complete historical job bindings;
	// explicit requires every non-selected side revision in InputBindings.
	// current and as-of are reserved and rejected until implemented.
	InputPolicy string
	// InputBindings are caller-supplied explicit input revisions, keyed by
	// repo and watched branch (branch defaults to master).
	InputBindings []client.BackfillInputBinding
}

// Revision is one selected historical revision (commit) on a branch.
type Revision struct {
	Commit         string `json:"commit"`
	Branch         string `json:"branch"`
	Parent         string `json:"parent"`
	Description    string `json:"description"`
	CreatedAt      string `json:"createdAt"`
	FailedJobCount int    `json:"failedJobCount,omitempty"`
}

// SkippedRevision is a revision in range that cannot be planned, with the
// reason made explicit instead of silently dropped.
type SkippedRevision struct {
	Commit string `json:"commit"`
	Branch string `json:"branch"`
	Reason string `json:"reason"`
}

// PlannedJob is one direct job: a pipeline processing one selected
// revision on one branch, with its complete frozen execution plan.
type PlannedJob struct {
	Pipeline        string                           `json:"pipeline"`
	Revision        string                           `json:"revision"`
	Branch          string                           `json:"branch"`
	InputPolicy     string                           `json:"inputPolicy"`
	InputBindings   []client.BackfillInputBinding    `json:"inputBindings"`
	PipelineVersion int                              `json:"pipelineVersion"`
	SpecCommit      string                           `json:"specCommit"`
	ImageDigest     *string                          `json:"imageDigest"`
	FrozenPipeline  *client.BackfillPipelineSnapshot `json:"frozenPipeline"`
}

// PipelineImpact is one directly affected or downstream pipeline.
type PipelineImpact struct {
	Name          string   `json:"name"`
	Role          string   `json:"role"` // direct | downstream
	Hop           int      `json:"hop"`  // 0 for direct, >=1 for downstream
	Branches      []string `json:"branches"`
	EstimatedJobs int      `json:"estimatedJobs"`
}

// Plan is the stable JSON dry-run document for `sandman backfill plan`.
// Building a plan performs reads only.
type Plan struct {
	SchemaVersion         int               `json:"schemaVersion"`
	DryRun                bool              `json:"dryRun"`
	Repo                  string            `json:"repo"`
	Branches              []string          `json:"branches"`
	From                  string            `json:"from"`
	To                    string            `json:"to"`
	FailedOnly            bool              `json:"failedOnly"`
	MaxConcurrency        int               `json:"maxConcurrency"`
	DownstreamPolicy      string            `json:"downstreamPolicy"`
	DestinationBranch     string            `json:"destinationBranch"`
	FailurePolicy         string            `json:"failurePolicy"`
	InputPolicy           string            `json:"inputPolicy,omitempty"`
	Revisions             []Revision        `json:"revisions"`
	SkippedRevisions      []SkippedRevision `json:"skippedRevisions"`
	ExcludedRevisionCount int               `json:"excludedRevisionCount"`
	AffectedPipelines     []PipelineImpact  `json:"affectedPipelines"`
	PlannedJobs           []PlannedJob      `json:"plannedJobs"`
	EstimatedJobCount     int               `json:"estimatedJobCount"`
	Warnings              []string          `json:"warnings"`

	// showInputPolicy controls whether the top-level inputPolicy field is
	// emitted, preserving the additive JSON contract for existing
	// single-input default plans while surfacing policy for explicit
	// requests and multi-input plans.
	showInputPolicy bool
}

// MarshalJSON preserves the existing top-level plan shape for single-input
// default plans (no inputPolicy key) while emitting it for explicit requests
// and multi-input plans.
func (p Plan) MarshalJSON() ([]byte, error) {
	type alias Plan
	aux := alias(p)
	if !p.showInputPolicy {
		aux.InputPolicy = ""
	}
	return json.Marshal(aux)
}

// Plan validates req, reads live state through c, and returns a dry-run
// plan. It never creates jobs, commits, branches, or any other state.
func BuildPlan(c Client, req Request) (*Plan, error) {
	if c == nil {
		return nil, fmt.Errorf("backfill plan: nil client")
	}
	repo := strings.TrimSpace(req.Repo)
	if repo == "" {
		return nil, fmt.Errorf("backfill plan: repository is required")
	}
	branches, err := normalizeBranches(req.Branches)
	if err != nil {
		return nil, fmt.Errorf("backfill plan: %w", err)
	}
	from := strings.TrimSpace(req.From)
	to := strings.TrimSpace(req.To)
	policy, err := normalizePolicy(req.Downstream)
	if err != nil {
		return nil, fmt.Errorf("backfill plan: %w", err)
	}
	if req.MaxConcurrency < 1 {
		return nil, fmt.Errorf("backfill plan: max concurrency must be >= 1 (got %d)", req.MaxConcurrency)
	}
	destination := strings.TrimSpace(req.DestinationBranch)
	if destination == "" {
		destination = DefaultDestinationBranch
	}
	if !validBranch(destination) {
		return nil, fmt.Errorf("backfill plan: invalid destination branch %q", destination)
	}
	failurePolicy, err := normalizeFailurePolicy(req.FailurePolicy)
	if err != nil {
		return nil, fmt.Errorf("backfill plan: %w", err)
	}
	inputPolicy, err := normalizeInputPolicy(req.InputPolicy)
	if err != nil {
		return nil, fmt.Errorf("backfill plan: %w", err)
	}
	explicitBindings, err := normalizeExplicitBindings(c, req.InputBindings)
	if err != nil {
		return nil, err
	}

	branchSet := make(map[string]bool, len(branches))
	for _, b := range branches {
		branchSet[b] = true
	}

	// Read one linear history per selected branch and select the inclusive
	// from/to window in each. Endpoints must exist on every selected branch:
	// a range that addresses only some selected branches is ambiguous, so it
	// fails instead of silently skipping work.
	var revisions []Revision
	var skipped []SkippedRevision
	excluded := 0
	for _, branch := range branches {
		history, err := c.CommitHistory(repo, branch)
		if err != nil {
			return nil, fmt.Errorf("backfill plan: history of %s@%s: %w", repo, branch, err)
		}
		fromIdx, toIdx, err := rangeBounds(repo, branch, history, from, to)
		if err != nil {
			return nil, fmt.Errorf("backfill plan: %w", err)
		}
		for _, cm := range history[fromIdx : toIdx+1] {
			if !cm.Finished {
				skipped = append(skipped, SkippedRevision{
					Commit: cm.ID,
					Branch: branch,
					Reason: "revision is not finished",
				})
				continue
			}
			failedCount := 0
			if req.FailedOnly {
				n, err := failedJobCount(c, cm.ID)
				if err != nil {
					return nil, fmt.Errorf("backfill plan: failed jobs for revision %s: %w", cm.ID, err)
				}
				if n == 0 {
					excluded++
					continue
				}
				failedCount = n
			}
			revisions = append(revisions, Revision{
				Commit:         cm.ID,
				Branch:         branch,
				Parent:         cm.ParentID,
				Description:    cm.Description,
				CreatedAt:      cm.CreatedAt,
				FailedJobCount: failedCount,
			})
		}
	}

	pipelines, err := c.ListPipelines()
	if err != nil {
		return nil, fmt.Errorf("backfill plan: list pipelines: %w", err)
	}

	// Which selected branches each pipeline directly consumes on repo.
	directWatch := directPipelineBranches(pipelines, repo, branchSet)

	// A backfill publishes to an explicit destination branch in each
	// affected pipeline's output repository. It must never silently change
	// a normal pipeline output branch or a selected source branch on the
	// source repository.
	pipelineByName := make(map[string]client.PipelineInfo, len(pipelines))
	for _, p := range pipelines {
		pipelineByName[p.Name] = p
	}
	for name := range directWatch {
		p := pipelineByName[name]
		normal := p.OutputBranch
		if normal == "" {
			normal = DefaultBranch
		}
		if destination == normal {
			return nil, fmt.Errorf("backfill plan: destination branch %q conflicts with pipeline %q normal output branch %q (choose a separate destination branch)", destination, name, normal)
		}
		if p.Name == repo && branchSet[destination] {
			return nil, fmt.Errorf("backfill plan: destination branch %q is a selected source branch on repository %q", destination, repo)
		}
	}

	// Freeze one immutable execution snapshot per directly affected pipeline
	// before any job is planned. Snapshot sources that support it supply the
	// pipeline version, spec commit, resolved image digest, full pipeline
	// spec, resources, and side-effect policy; clients without snapshot
	// support fall back to the listed pipeline metadata.
	warnings := []string{}
	snapshots := make(map[string]client.BackfillPipelineSnapshot, len(directWatch))
	for name := range directWatch {
		p := pipelineByName[name]
		var snap client.BackfillPipelineSnapshot
		haveSnap := false
		if sc, ok := c.(SnapshotClient); ok {
			s, serr := sc.BackfillPipelineSnapshot(name, destination)
			if serr == nil {
				snap = s
				haveSnap = true
			} else {
				var ce *client.Error
				if !errors.As(serr, &ce) || ce.Status != 404 {
					warnings = append(warnings, fmt.Sprintf("pipeline %q frozen snapshot unavailable (%v); planning used listed metadata", name, serr))
				}
			}
		}
		if !haveSnap {
			snap = snapshotFromInfo(p, destination)
		}
		if err := normalizePipelineSnapshot(&snap, p, destination); err != nil {
			return nil, fmt.Errorf("backfill plan: pipeline %q: %w", name, err)
		}
		snapshots[name] = snap
	}

	plannedJobs := []PlannedJob{}
	directBranches := map[string]map[string]bool{}
	directCounts := map[string]int{}
	multiInput := false
	for _, rev := range revisions {
		names := make([]string, 0, len(directWatch))
		for name, watched := range directWatch {
			if watched[rev.Branch] {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			snap := snapshots[name]
			input := snap.Pipeline.Input
			if input == nil {
				input = pipelineByName[name].Input
			}
			bindings, berr := ResolveInputBindings(c, inputPolicy, name, input, repo, rev.Branch, rev.Commit, explicitBindings)
			if berr != nil {
				return nil, fmt.Errorf("backfill plan: %w", berr)
			}
			if len(bindings) > 1 {
				multiInput = true
			}
			snapCopy := clonePipelineSnapshot(snap)
			plannedJobs = append(plannedJobs, PlannedJob{
				Pipeline:        name,
				Revision:        rev.Commit,
				Branch:          rev.Branch,
				InputPolicy:     inputPolicy,
				InputBindings:   bindings,
				PipelineVersion: snap.Version,
				SpecCommit:      snap.SpecCommit,
				ImageDigest:     cloneStringPtr(snap.ImageDigest),
				FrozenPipeline:  &snapCopy,
			})
			directCounts[name]++
			if directBranches[name] == nil {
				directBranches[name] = map[string]bool{}
			}
			directBranches[name][rev.Branch] = true
		}
	}

	// Downstream propagation is derived from the static pipeline/repo graph
	// (internal/dag), never by simulating jobs or walking commit ancestry.
	downstreamEdges := downstreamGraph(pipelines)
	hop, order, downstreamNames := propagateDownstream(directCounts, downstreamEdges, policy)

	// Compute downstream estimates in BFS hop order. A downstream pipeline
	// is estimated at one job per planned job of each affected upstream
	// producer at a strictly lower hop; cycles are counted once.
	sort.Slice(order, func(i, j int) bool {
		if hop[order[i]] != hop[order[j]] {
			return hop[order[i]] < hop[order[j]]
		}
		return order[i] < order[j]
	})

	estimates := make(map[string]int, len(directCounts)+len(downstreamNames))
	for name, n := range directCounts {
		estimates[name] = n
	}
	for _, name := range order {
		est := 0
		for _, up := range upstreamProducers(name, downstreamEdges) {
			if hop[up] < hop[name] {
				est += estimates[up]
			}
		}
		estimates[name] = est
	}

	affected := make([]PipelineImpact, 0, len(directCounts)+len(downstreamNames))
	for name, n := range directCounts {
		bs := sortedKeys(directBranches[name])
		affected = append(affected, PipelineImpact{
			Name:          name,
			Role:          RoleDirect,
			Hop:           0,
			Branches:      bs,
			EstimatedJobs: n,
		})
	}
	for _, name := range downstreamNames {
		affected = append(affected, PipelineImpact{
			Name:          name,
			Role:          RoleDownstream,
			Hop:           hop[name],
			Branches:      []string{},
			EstimatedJobs: estimates[name],
		})
	}
	sort.Slice(affected, func(i, j int) bool {
		if affected[i].Hop != affected[j].Hop {
			return affected[i].Hop < affected[j].Hop
		}
		return affected[i].Name < affected[j].Name
	})

	total := 0
	for _, a := range affected {
		total += a.EstimatedJobs
	}

	if len(downstreamNames) > 0 {
		warnings = append(warnings, "downstream job counts are estimates along the shortest propagation path; actual execution may differ due to datum skipping and dedup")
	}
	if skipped == nil {
		skipped = []SkippedRevision{}
	}
	if revisions == nil {
		revisions = []Revision{}
	}

	return &Plan{
		SchemaVersion:         SchemaVersion,
		DryRun:                true,
		Repo:                  repo,
		Branches:              branches,
		From:                  from,
		To:                    to,
		FailedOnly:            req.FailedOnly,
		MaxConcurrency:        req.MaxConcurrency,
		DownstreamPolicy:      policy,
		DestinationBranch:     destination,
		FailurePolicy:         failurePolicy,
		InputPolicy:           inputPolicy,
		Revisions:             revisions,
		SkippedRevisions:      skipped,
		ExcludedRevisionCount: excluded,
		AffectedPipelines:     affected,
		PlannedJobs:           plannedJobs,
		EstimatedJobCount:     total,
		Warnings:              warnings,
		showInputPolicy:       strings.TrimSpace(req.InputPolicy) != "" || inputPolicy != InputPolicyOriginal || len(req.InputBindings) > 0 || multiInput,
	}, nil
}

func normalizeBranches(in []string) ([]string, error) {
	if len(in) == 0 {
		in = []string{DefaultBranch}
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		b := strings.TrimSpace(raw)
		if b == "" {
			return nil, fmt.Errorf("branch name cannot be empty")
		}
		if !validBranch(b) {
			return nil, fmt.Errorf("invalid branch name %q", b)
		}
		if seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, b)
	}
	sort.Strings(out)
	return out, nil
}

func validBranch(b string) bool {
	return b != "" && b != "." && b != ".." && !strings.ContainsAny(b, "/\\")
}

func normalizePolicy(p string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", PolicyNone:
		return PolicyNone, nil
	case PolicyDirect:
		return PolicyDirect, nil
	case PolicyAll:
		return PolicyAll, nil
	default:
		return "", fmt.Errorf("invalid downstream policy %q (use none, direct, or all)", p)
	}
}

func normalizeFailurePolicy(p string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", FailureContinue:
		return FailureContinue, nil
	case FailureStop:
		return FailureStop, nil
	default:
		return "", fmt.Errorf("invalid failure policy %q (use continue or stop)", p)
	}
}

func rangeBounds(repo, branch string, history []client.Commit, from, to string) (int, int, error) {
	find := func(rev string) int {
		for i, cm := range history {
			if cm.ID == rev {
				return i
			}
		}
		return -1
	}
	fromIdx, toIdx := 0, len(history)-1
	if from != "" {
		fromIdx = find(from)
		if fromIdx < 0 {
			return 0, 0, fmt.Errorf("from revision %q not found on %s@%s (ranges take commit ids; select branches with --branch)", from, repo, branch)
		}
	}
	if to != "" {
		toIdx = find(to)
		if toIdx < 0 {
			return 0, 0, fmt.Errorf("to revision %q not found on %s@%s (ranges take commit ids; select branches with --branch)", to, repo, branch)
		}
	}
	if len(history) == 0 {
		return 0, 0, fmt.Errorf("branch %s@%s has no revisions", repo, branch)
	}
	if fromIdx > toIdx {
		return 0, 0, fmt.Errorf("invalid range on %s@%s: from revision %q is not an ancestor of to revision %q", repo, branch, from, to)
	}
	return fromIdx, toIdx, nil
}

// failedJobCount asks for one bounded page of failed jobs consuming the
// revision. Limit 1 keeps the lookup bounded; Total still reports the full
// failed-job count.
func failedJobCount(c Client, commitID string) (int, error) {
	page, err := c.QueryJobs(client.JobQuery{
		InputCommits: []string{commitID},
		States:       []string{"failure"},
		Limit:        1,
	})
	if err != nil {
		return 0, err
	}
	n := len(page.Jobs)
	if page.Total > n {
		n = page.Total
	}
	return n, nil
}

// directPipelineBranches reports, for each pipeline, which selected branches
// it watches on repo.
func directPipelineBranches(pipelines []client.PipelineInfo, repo string, selected map[string]bool) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, p := range pipelines {
		matched := map[string]bool{}
		// Use the exact recursive leaf enumeration dispatch materializes so
		// planner discovery and dispatch binding sets can never diverge on
		// nested cross/join/group/union inputs.
		for _, leaf := range execution.InputLeaves(p.Input) {
			in := leaf.Input
			if inputRepo(p.Name, &in) != repo {
				continue
			}
			b := client.InputBranch(in)
			if selected[b] {
				matched[b] = true
			}
		}
		if len(matched) > 0 {
			out[p.Name] = matched
		}
	}
	return out
}

// inputRepo resolves the repository an input side consumes, including the
// derived names for git and cron inputs (matching internal/dag).
func inputRepo(pipeline string, in *client.Input) string {
	if in.Repo != "" {
		return in.Repo
	}
	if in.Git != nil {
		if in.Name != "" {
			return in.Name
		}
		return gitRepoName(in.Git.URL)
	}
	if in.Cron != "" && in.Name != "" {
		return pipeline + "-" + in.Name
	}
	return ""
}

func gitRepoName(u string) string {
	trimmed := strings.TrimSuffix(u, ".git")
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}

// downstreamGraph maps each pipeline name to the pipelines consuming its
// output repository (named after the pipeline), derived from internal/dag.
func downstreamGraph(pipelines []client.PipelineInfo) map[string][]string {
	g := dag.Build(pipelines, nil, nil)
	consumers := map[string][]string{}
	seen := map[string]map[string]bool{}
	for _, e := range g.Edges {
		if e.Type != "input" {
			continue
		}
		repo := strings.TrimPrefix(e.From, "repo:")
		pipe := strings.TrimPrefix(e.To, "pipeline:")
		if seen[repo] == nil {
			seen[repo] = map[string]bool{}
		}
		if seen[repo][pipe] {
			continue
		}
		seen[repo][pipe] = true
		consumers[repo] = append(consumers[repo], pipe)
	}
	out := map[string][]string{}
	for _, p := range pipelines {
		for _, d := range consumers[p.Name] {
			if d != p.Name {
				out[p.Name] = append(out[p.Name], d)
			}
		}
		sort.Strings(out[p.Name])
	}
	return out
}

// propagateDownstream returns minimum hop distance from direct pipelines,
// downstream names in discovery order, and the downstream set.
func propagateDownstream(direct map[string]int, edges map[string][]string, policy string) (map[string]int, []string, []string) {
	hop := map[string]int{}
	var queue []string
	for name := range direct {
		hop[name] = 0
		queue = append(queue, name)
	}
	sort.Strings(queue)
	downstream := map[string]bool{}
	var order []string
	if policy == PolicyNone {
		return hop, order, nil
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if policy == PolicyDirect && hop[cur] >= 1 {
			continue
		}
		for _, d := range edges[cur] {
			if _, isDirect := direct[d]; isDirect {
				continue
			}
			if _, seen := hop[d]; seen {
				continue
			}
			hop[d] = hop[cur] + 1
			downstream[d] = true
			order = append(order, d)
			queue = append(queue, d)
		}
	}
	names := make([]string, 0, len(downstream))
	for n := range downstream {
		names = append(names, n)
	}
	sort.Strings(names)
	return hop, order, names
}

func upstreamProducers(name string, edges map[string][]string) []string {
	var ups []string
	for from, tos := range edges {
		for _, to := range tos {
			if to == name {
				ups = append(ups, from)
				break
			}
		}
	}
	sort.Strings(ups)
	return ups
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
