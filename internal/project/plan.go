package project

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"sandman/client"
)

// LiveClient is the read-only control-plane surface planning needs. It only
// issues GET requests, so planning can never mutate server state.
type LiveClient interface {
	ListRepos() ([]client.Repo, error)
	ListPipelines() ([]client.PipelineInfo, error)
	ListSecrets() ([]client.SecretInfo, error)
}

// Pipeline actions reported by a plan and applied by ApplyPlan.
const (
	ActionCreate = "create"
	ActionUpdate = "update"
	ActionNoop   = "noop"
)

// RepoChange describes one declared repository's relation to live state.
type RepoChange struct {
	Name   string `json:"name"`
	Action string `json:"action"` // create | unchanged
}

// PipelineChange is one declared pipeline's desired-vs-actual result.
// Version is the version that will exist after apply (1 for a create,
// current+1 for an update, current for a no-op).
type PipelineChange struct {
	Name           string   `json:"name"`
	Action         string   `json:"action"` // create | update | noop
	CurrentVersion int      `json:"currentVersion,omitempty"`
	Version        int      `json:"version"`
	ChangedFields  []string `json:"changedFields,omitempty"`
	Reprocess      bool     `json:"reprocess,omitempty"`
}

// ResourceRequirement reports one declared resource profile and the
// pipelines that reference it.
type ResourceRequirement struct {
	Name      string                   `json:"name"`
	Pipelines []string                 `json:"pipelines,omitempty"`
	Requests  *client.ResourceRequests `json:"requests,omitempty"`
	Limits    *client.ResourceLimits   `json:"limits,omitempty"`
}

// ReprocessingEntry notes a pipeline likely to process data or re-run work
// as a consequence of the plan.
type ReprocessingEntry struct {
	Pipeline string `json:"pipeline"`
	Reason   string `json:"reason"`
}

// Plan is the stable desired-vs-actual result shared by `sandman plan` and
// `sandman apply`. Building a plan performs only reads.
type Plan struct {
	File                        string                `json:"file,omitempty"`
	Context                     *ContextSummary       `json:"context,omitempty"`
	Project                     string                `json:"project"`
	NoChanges                   bool                  `json:"noChanges"`
	NewRepos                    []string              `json:"newRepos"`
	RepoChanges                 []RepoChange          `json:"repoChanges,omitempty"`
	Pipelines                   []PipelineChange      `json:"pipelines"`
	MissingSecrets              []string              `json:"missingSecrets"`
	Resources                   []ResourceRequirement `json:"resources"`
	AffectedDownstreamPipelines []string              `json:"affectedDownstreamPipelines"`
	LikelyReprocessing          []ReprocessingEntry   `json:"likelyReprocessing"`

	// desired holds the resolved, unmodified client.Pipeline specs for
	// ApplyPlan; snapshot records the live shape the plan was computed from
	// so concurrent drift is detected before mutation.
	desired  map[string]client.Pipeline
	snapshot *planSnapshot
}

type planSnapshot struct {
	repoPresent      map[string]bool
	pipelineVersions map[string]int    // 0 = absent
	pipelineSpecs    map[string]string // canonical live spec JSON, absent = ""
}

type liveState struct {
	repos     []client.Repo
	pipelines []client.PipelineInfo
	secrets   []client.SecretInfo
}

func fetchState(c LiveClient) (liveState, error) {
	repos, err := c.ListRepos()
	if err != nil {
		return liveState{}, fmt.Errorf("list repos: %w", err)
	}
	pipelines, err := c.ListPipelines()
	if err != nil {
		return liveState{}, fmt.Errorf("list pipelines: %w", err)
	}
	secrets, err := c.ListSecrets()
	if err != nil {
		return liveState{}, fmt.Errorf("list secrets: %w", err)
	}
	return liveState{repos: repos, pipelines: pipelines, secrets: secrets}, nil
}

// PlanLive validates p with the same model apply uses, reads live state,
// and returns the desired-vs-actual plan. It never mutates server state.
func PlanLive(c LiveClient, p *Project, file string) (*Plan, error) {
	if p == nil {
		return nil, fmt.Errorf("plan: nil project")
	}
	specs, err := p.ClientPipelines()
	if err != nil {
		return nil, err
	}
	st, err := fetchState(c)
	if err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}
	return buildPlan(p, specs, file, st)
}

func buildPlan(p *Project, specs []client.Pipeline, file string, st liveState) (*Plan, error) {
	livePipes := make(map[string]client.PipelineInfo, len(st.pipelines))
	for _, pi := range st.pipelines {
		livePipes[pi.Name] = pi
	}
	liveRepos := make(map[string]bool, len(st.repos))
	for _, r := range st.repos {
		liveRepos[r.Name] = true
	}
	liveSecrets := make(map[string]bool, len(st.secrets))
	for _, s := range st.secrets {
		liveSecrets[s.Name] = true
	}

	specByName := make(map[string]client.Pipeline, len(specs))
	for _, spec := range specs {
		specByName[spec.Name] = spec
	}

	plan := &Plan{
		File:                        file,
		Project:                     p.Name,
		NewRepos:                    []string{},
		RepoChanges:                 []RepoChange{},
		Pipelines:                   []PipelineChange{},
		MissingSecrets:              []string{},
		Resources:                   []ResourceRequirement{},
		AffectedDownstreamPipelines: []string{},
		LikelyReprocessing:          []ReprocessingEntry{},
		desired:                     specByName,
		snapshot: &planSnapshot{
			repoPresent:      map[string]bool{},
			pipelineVersions: map[string]int{},
			pipelineSpecs:    map[string]string{},
		},
	}

	for _, r := range p.Repos {
		plan.snapshot.repoPresent[r.Name] = liveRepos[r.Name]
		if !liveRepos[r.Name] {
			plan.NewRepos = append(plan.NewRepos, r.Name)
			plan.RepoChanges = append(plan.RepoChanges, RepoChange{Name: r.Name, Action: ActionCreate})
		} else {
			plan.RepoChanges = append(plan.RepoChanges, RepoChange{Name: r.Name, Action: "unchanged"})
		}
	}
	sort.Strings(plan.NewRepos)

	hasChanges := len(plan.NewRepos) > 0
	changedPipelines := map[string]bool{}
	for _, pl := range p.Pipelines {
		spec, ok := specByName[pl.Name]
		if !ok {
			return nil, fmt.Errorf("plan: resolved pipeline %q missing", pl.Name)
		}
		live, exists := livePipes[pl.Name]
		ch := PipelineChange{Name: pl.Name, Reprocess: pl.Reprocess}
		if !exists {
			ch.Action = ActionCreate
			ch.Version = 1
			plan.snapshot.pipelineVersions[pl.Name] = 0
			hasChanges = true
			changedPipelines[pl.Name] = true
		} else {
			plan.snapshot.pipelineVersions[pl.Name] = live.Version
			if live.Transform == nil {
				return nil, fmt.Errorf("plan: live pipeline %q is incomplete (its definition is missing)", pl.Name)
			}
			liveSpec := pipelineFromInfo(live)
			plan.snapshot.pipelineSpecs[pl.Name] = canonicalJSON(liveSpec)
			desiredNorm := normalizePipelineSpec(spec)
			fields := diffPipelineFields(desiredNorm, liveSpec)
			ch.CurrentVersion = live.Version
			if len(fields) == 0 {
				ch.Action = ActionNoop
				ch.Version = live.Version
			} else {
				ch.Action = ActionUpdate
				ch.Version = live.Version + 1
				ch.ChangedFields = fields
				hasChanges = true
				changedPipelines[pl.Name] = true
			}
		}
		plan.Pipelines = append(plan.Pipelines, ch)
	}
	plan.NoChanges = !hasChanges

	for _, s := range p.Secrets {
		if !liveSecrets[s.Name] {
			plan.MissingSecrets = append(plan.MissingSecrets, s.Name)
		}
	}
	sort.Strings(plan.MissingSecrets)

	plan.Resources = buildResourceRequirements(p)
	plan.AffectedDownstreamPipelines, plan.LikelyReprocessing = buildImpact(p, specs, plan, st)

	return plan, nil
}

func buildResourceRequirements(p *Project) []ResourceRequirement {
	users := map[string][]string{}
	for _, pl := range p.Pipelines {
		if pl.Resources != "" {
			users[pl.Resources] = append(users[pl.Resources], pl.Name)
		}
	}
	profiles := make([]Resource, len(p.Resources))
	copy(profiles, p.Resources)
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Name < profiles[j].Name })
	out := make([]ResourceRequirement, 0, len(profiles))
	for _, r := range profiles {
		rr := ResourceRequirement{Name: r.Name, Pipelines: append([]string(nil), users[r.Name]...)}
		sort.Strings(rr.Pipelines)
		if r.Requests != nil {
			req := &client.ResourceRequests{}
			if r.Requests.CPU != nil {
				req.CPU = *r.Requests.CPU
			}
			if r.Requests.Memory != nil {
				req.Memory = *r.Requests.Memory
			}
			if r.Requests.Disk != nil {
				req.Disk = *r.Requests.Disk
			}
			if r.Requests.GPU != nil {
				req.GPU = *r.Requests.GPU
			}
			rr.Requests = req
		}
		if r.Limits != nil {
			lim := &client.ResourceLimits{}
			if r.Limits.CPU != nil {
				lim.CPU = *r.Limits.CPU
			}
			if r.Limits.Memory != nil {
				lim.Memory = *r.Limits.Memory
			}
			rr.Limits = lim
		}
		out = append(out, rr)
	}
	return out
}

func buildImpact(p *Project, specs []client.Pipeline, plan *Plan, st liveState) ([]string, []ReprocessingEntry) {
	changedPipelines := map[string]bool{}
	affectedRepos := map[string]bool{}
	for _, r := range plan.NewRepos {
		affectedRepos[r] = true
	}
	for _, ch := range plan.Pipelines {
		switch ch.Action {
		case ActionCreate, ActionUpdate:
			changedPipelines[ch.Name] = true
			affectedRepos[ch.Name] = true
		}
	}

	specByName := make(map[string]client.Pipeline, len(specs))
	for _, s := range specs {
		specByName[s.Name] = s
	}

	// Affected downstream pipelines: live pipelines other than the ones
	// being changed that consume a new declared repo or a changed
	// pipeline's output repo.
	downstream := []string{}
	downstreamRepos := map[string][]string{}
	for _, live := range st.pipelines {
		if changedPipelines[live.Name] || live.Input == nil {
			continue
		}
		var hit []string
		walkInputs(live.Input, func(in *client.Input) {
			if in.Repo != "" && affectedRepos[in.Repo] {
				hit = appendUnique(hit, in.Repo)
			}
		})
		if len(hit) > 0 {
			sort.Strings(hit)
			downstream = append(downstream, live.Name)
			downstreamRepos[live.Name] = hit
		}
	}
	sort.Strings(downstream)

	var reprocessing []ReprocessingEntry
	for _, ch := range plan.Pipelines {
		switch ch.Action {
		case ActionCreate:
			reason := "new pipeline processes its current input head once created"
			if ch.Reprocess {
				reason = "new pipeline with reprocess requested processes its current input head"
			}
			reprocessing = append(reprocessing, ReprocessingEntry{Pipeline: ch.Name, Reason: reason})
		case ActionUpdate:
			reason := "pipeline update re-runs its current input head under the new version"
			if ch.Reprocess {
				reason = "pipeline update requests reprocess: head and datums re-run under the new version"
			}
			reprocessing = append(reprocessing, ReprocessingEntry{Pipeline: ch.Name, Reason: reason})
		}
	}
	for _, name := range downstream {
		reprocessing = append(reprocessing, ReprocessingEntry{
			Pipeline: name,
			Reason:   "downstream of changed repository " + strings.Join(downstreamRepos[name], ", "),
		})
	}
	if reprocessing == nil {
		reprocessing = []ReprocessingEntry{}
	}
	return downstream, reprocessing
}

func appendUnique(in []string, v string) []string {
	for _, x := range in {
		if x == v {
			return in
		}
	}
	return append(in, v)
}

func pipelineFromInfo(pi client.PipelineInfo) client.Pipeline {
	return client.Pipeline{
		Name:         pi.Name,
		Description:  pi.Description,
		Transform:    pi.Transform,
		Input:        pi.Input,
		Parallelism:  pi.Parallelism,
		ChunkSpec:    pi.ChunkSpec,
		MaxQueueSize: pi.MaxQueueSize,
		Autoscaling:  pi.Autoscaling,
		Standby:      pi.Standby,
		OutputBranch: pi.OutputBranch,
		Reprocess:    pi.Reprocess,
		EnableStats:  pi.EnableStats,
		Placement:    pi.Placement,
		Spout:        pi.Spout,
		Service:      pi.Service,
		Egress:       pi.Egress,
		Requires:     pi.Requires,
		Quality:      pi.Quality,
	}
}

// normalizePipelineSpec copies a desired spec and applies the same input
// default materialization and cron/git/trigger derivations the control
// plane performs during validate-and-plan, so desired-vs-actual comparison
// does not report spurious changes.
func normalizePipelineSpec(p client.Pipeline) client.Pipeline {
	b, err := json.Marshal(p)
	if err != nil {
		return p
	}
	var out client.Pipeline
	if err := json.Unmarshal(b, &out); err != nil {
		return p
	}
	out.Update = false
	if out.Input != nil {
		materializeInputDefaults(out.Input)
		deriveCronRepos(&out)
		deriveGitRepos(&out)
		deriveTriggerBranches(&out)
	}
	return out
}

func materializeInputDefaults(in *client.Input) {
	if in == nil {
		return
	}
	if in.Name == "" {
		in.Name = envName(in.Repo)
	}
	if in.Branch == "" {
		in.Branch = "master"
	}
	for i := range in.Cross {
		materializeInputDefaults(&in.Cross[i])
	}
	for i := range in.Join {
		materializeInputDefaults(&in.Join[i])
	}
	for i := range in.Group {
		materializeInputDefaults(&in.Group[i])
	}
	for i := range in.Union {
		materializeInputDefaults(&in.Union[i])
	}
}

func deriveCronRepos(p *client.Pipeline) {
	walkInputs(p.Input, func(in *client.Input) {
		if in.Cron != "" {
			in.Repo = p.Name + "-" + in.Name
			if in.Glob == "" {
				in.Glob = "/*"
			}
		}
	})
}

func deriveGitRepos(p *client.Pipeline) {
	walkInputs(p.Input, func(in *client.Input) {
		if in.Git != nil {
			name := in.Name
			if name == "" {
				name = gitRepoName(in.Git.URL)
			}
			in.Repo = name
			in.Name = envName(name)
			if in.Glob == "" {
				in.Glob = "/"
			}
			if in.Git.Branch != "" {
				in.Branch = in.Git.Branch
			} else {
				in.Branch = "master"
			}
		}
	})
}

func deriveTriggerBranches(p *client.Pipeline) {
	pos := 0
	walkInputs(p.Input, func(in *client.Input) {
		if in.Trigger != nil && in.Trigger.SizeBytes > 0 {
			if in.Trigger.Branch == "" {
				if in.Branch == "" {
					in.Trigger.Branch = "master"
				} else {
					in.Trigger.Branch = in.Branch
				}
			}
			in.Branch = fmt.Sprintf("%s-%d", p.Name, pos)
		}
		pos++
	})
}

func walkInputs(in *client.Input, visit func(*client.Input)) {
	if in == nil {
		return
	}
	for i := range in.Cross {
		walkInputs(&in.Cross[i], visit)
	}
	for i := range in.Union {
		walkInputs(&in.Union[i], visit)
	}
	for i := range in.Join {
		walkInputs(&in.Join[i], visit)
	}
	for i := range in.Group {
		walkInputs(&in.Group[i], visit)
	}
	visit(in)
}

func diffPipelineFields(desired, live client.Pipeline) []string {
	type field struct {
		name string
		a, b any
	}
	fields := []field{
		{"description", desired.Description, live.Description},
		{"transform", desired.Transform, live.Transform},
		{"input", desired.Input, live.Input},
		{"parallelism", desired.Parallelism, live.Parallelism},
		{"chunkSpec", desired.ChunkSpec, live.ChunkSpec},
		{"maxQueueSize", desired.MaxQueueSize, live.MaxQueueSize},
		{"autoscaling", desired.Autoscaling, live.Autoscaling},
		{"standby", desired.Standby, live.Standby},
		{"outputBranch", desired.OutputBranch, live.OutputBranch},
		{"reprocess", desired.Reprocess, live.Reprocess},
		{"enableStats", desired.EnableStats, live.EnableStats},
		{"placement", desired.Placement, live.Placement},
		{"spout", desired.Spout, live.Spout},
		{"service", desired.Service, live.Service},
		{"egress", desired.Egress, live.Egress},
		{"requires", desired.Requires, live.Requires},
		{"quality", desired.Quality, live.Quality},
	}
	var changed []string
	for _, f := range fields {
		if !jsonEqual(f.a, f.b) {
			changed = append(changed, f.name)
		}
	}
	return changed
}

func canonicalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func jsonEqual(a, b any) bool {
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return fmt.Sprint(a) == fmt.Sprint(b)
	}
	return string(ab) == string(bb)
}
