package project

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"sandman/client"
)

// ApplyClient is the existing control-plane client surface apply uses:
// repository creation/deletion, pipeline transaction staging/finish/abort,
// and read-only inspection. Every pipeline mutation is staged into one
// transaction and applied through the server's existing transaction
// validation/planning/rollback path.
type ApplyClient interface {
	LiveClient
	CreateRepo(name string) error
	DeleteRepo(name string, force bool) error
	StartTransaction() (string, error)
	CreatePipelineTx(p client.Pipeline, tx string) error
	FinishTransaction(tx string) error
	DeleteTransaction(tx string) error
}

// MissingSecretsError blocks apply when declared secrets are absent from
// the control plane's secret store.
type MissingSecretsError struct {
	Missing []string
}

func (e *MissingSecretsError) Error() string {
	return fmt.Sprintf("missing secrets: %s — create them out of band (for example `sandman secret create <name> <json-file>`) before applying; secret values are never stored in the project file",
		strings.Join(e.Missing, ", "))
}

// DriftError reports that live state changed between planning and apply,
// or concurrently with transaction staging, so apply refuses to overwrite
// or partially deploy.
type DriftError struct {
	Details []string
}

func (e *DriftError) Error() string {
	return "concurrent drift detected: " + strings.Join(e.Details, "; ")
}

// ApplyResult is the stable result of applying a project plan.
type ApplyResult struct {
	File             string           `json:"file,omitempty"`
	Context          *ContextSummary  `json:"context,omitempty"`
	Project          string           `json:"project"`
	NoChanges        bool             `json:"noChanges"`
	CreatedRepos     []string         `json:"createdRepos"`
	CreatedPipelines []PipelineChange `json:"createdPipelines"`
	UpdatedPipelines []PipelineChange `json:"updatedPipelines"`
	TransactionID    string           `json:"transactionId,omitempty"`
	IdempotencyKey   string           `json:"idempotencyKey,omitempty"`
	Replayed         bool             `json:"replayed,omitempty"`
}

// ApplyOptions configures project apply. IdempotencyKey is the persistent
// deployment identity used to retry discovery after an ambiguous response;
// when empty, a fresh key is generated for the mutation attempt.
type ApplyOptions struct {
	IdempotencyKey string
	// Workspace and Environment optionally bind deployed resources to a
	// workspace environment selected through project bindings or --environment.
	Workspace   string
	Environment string
}

// ApplyLive computes a fresh plan and applies it.
func ApplyLive(c ApplyClient, p *Project, file string) (*ApplyResult, error) {
	return ApplyLiveWithOptions(c, p, file, ApplyOptions{})
}

// ApplyLiveWithOptions computes a fresh plan and applies it with options.
func ApplyLiveWithOptions(c ApplyClient, p *Project, file string, opts ApplyOptions) (*ApplyResult, error) {
	plan, err := PlanLive(c, p, file)
	if err != nil {
		return nil, err
	}
	return ApplyPlanWithOptions(c, p, plan, opts)
}

// ApplyPlan applies a previously computed plan with default options.
func ApplyPlan(c ApplyClient, p *Project, plan *Plan) (*ApplyResult, error) {
	return ApplyPlanWithOptions(c, p, plan, ApplyOptions{})
}

// ApplyPlanWithOptions applies a previously computed plan. When the client
// exposes the idempotent deployment API, missing declared repositories are
// created by the server inside the authoritative transaction and the
// deployment outcome is durable across a lost response; a retry with the
// same idempotency key discovers the original result instead of duplicating
// or compensating it. The legacy client surface keeps its existing
// transaction+repository behavior.
func ApplyPlanWithOptions(c ApplyClient, p *Project, plan *Plan, opts ApplyOptions) (*ApplyResult, error) {
	if p == nil {
		return nil, fmt.Errorf("apply: nil project")
	}
	if plan == nil {
		return nil, fmt.Errorf("apply: nil plan")
	}
	if dc, ok := c.(deploymentApplyClient); ok {
		return applyPlanDeployment(dc, p, plan, opts)
	}
	if opts.IdempotencyKey != "" {
		return nil, fmt.Errorf("apply: control plane client does not support idempotent deployments")
	}
	return applyPlanLegacy(c, p, plan)
}

// applyPlanLegacy applies a plan through the original transaction API: the
// client creates missing repositories separately, stages pipeline ops, and
// finishes atomically. If any step fails, staged operations are aborted and
// repositories created by this attempt are removed.
func applyPlanLegacy(c ApplyClient, p *Project, plan *Plan) (*ApplyResult, error) {
	if p == nil {
		return nil, fmt.Errorf("apply: nil project")
	}
	if plan == nil {
		return nil, fmt.Errorf("apply: nil plan")
	}
	specs, err := p.ClientPipelines()
	if err != nil {
		return nil, err
	}
	desired := make(map[string]client.Pipeline, len(specs))
	for _, spec := range specs {
		desired[spec.Name] = spec
	}

	st, err := fetchState(c)
	if err != nil {
		return nil, fmt.Errorf("apply: %w", err)
	}
	if err := verifyPreconditions(p, plan, st); err != nil {
		return nil, err
	}

	result := &ApplyResult{
		File:             plan.File,
		Project:          p.Name,
		CreatedRepos:     []string{},
		CreatedPipelines: []PipelineChange{},
		UpdatedPipelines: []PipelineChange{},
	}

	var changed []PipelineChange
	for _, ch := range plan.Pipelines {
		if ch.Action == ActionCreate || ch.Action == ActionUpdate {
			changed = append(changed, ch)
		}
	}
	newRepos := append([]string(nil), plan.NewRepos...)
	sort.Strings(newRepos)
	if len(changed) == 0 && len(newRepos) == 0 {
		result.NoChanges = true
		return result, nil
	}

	if len(changed) == 0 {
		// Only declared repositories need creating; no pipeline
		// transaction is required.
		created, err := createRepos(c, newRepos)
		if err != nil {
			return nil, fmt.Errorf("apply: %w", err)
		}
		result.CreatedRepos = created
		return result, nil
	}

	tx, err := c.StartTransaction()
	if err != nil {
		return nil, fmt.Errorf("apply: start transaction: %w", err)
	}
	var createdRepos []string
	rollback := func() error {
		var errs []error
		if tx != "" {
			if aerr := abortTransaction(c, tx); aerr != nil {
				errs = append(errs, fmt.Errorf("abort transaction %s: %w", tx, aerr))
			}
		}
		if rerr := rollbackRepos(c, createdRepos); rerr != nil {
			errs = append(errs, rerr)
		}
		return errors.Join(errs...)
	}

	// Stage every pipeline create/update before creating repos: staging
	// validates each definition through the control plane's shared
	// validate-and-plan path, and a staging rejection aborts with no
	// repository side effects.
	for _, ch := range changed {
		spec, ok := desired[ch.Name]
		if !ok {
			rbErr := rollback()
			if rbErr != nil {
				return nil, fmt.Errorf("apply: resolved pipeline %q missing (rollback: %v)", ch.Name, rbErr)
			}
			return nil, fmt.Errorf("apply: resolved pipeline %q missing", ch.Name)
		}
		spec.Update = ch.Action == ActionUpdate
		if err := c.CreatePipelineTx(spec, tx); err != nil {
			rbErr := rollback()
			if rbErr != nil {
				return nil, fmt.Errorf("apply: stage pipeline %q: %w (recovery: %v)", ch.Name, err, rbErr)
			}
			return nil, fmt.Errorf("apply: stage pipeline %q: %w", ch.Name, err)
		}
	}

	// Re-check preconditions after staging. A concurrent change before an
	// update was staged would have been captured as the server's baseline,
	// so it must be detected here; changes after staging are caught by the
	// server's transaction baseline at finish.
	stAfter, err := fetchState(c)
	if err != nil {
		rbErr := rollback()
		if rbErr != nil {
			return nil, fmt.Errorf("apply: re-read state after staging: %w (recovery: %v)", err, rbErr)
		}
		return nil, fmt.Errorf("apply: re-read state after staging: %w", err)
	}
	if err := verifyPreconditions(p, plan, stAfter); err != nil {
		rbErr := rollback()
		if rbErr != nil {
			return nil, fmt.Errorf("apply: %w (recovery: %v)", err, rbErr)
		}
		return nil, err
	}

	created, err := createRepos(c, newRepos)
	createdRepos = created
	if err != nil {
		rbErr := rollback()
		if rbErr != nil {
			return nil, fmt.Errorf("apply: %w (recovery: %v)", err, rbErr)
		}
		return nil, fmt.Errorf("apply: %w", err)
	}

	if err := c.FinishTransaction(tx); err != nil {
		// Unknown completion (connection loss/EOF/5xx) must never trigger
		// compensating repository deletion: the server may already have
		// committed the pipelines and the repositories they depend on.
		if client.IsAmbiguousCompletion(err) {
			return nil, fmt.Errorf("apply: finish transaction %s: %w (outcome unknown; repositories created by this attempt were not deleted; retry apply to reconcile)", tx, err)
		}
		rbErr := rollback()
		if rbErr != nil {
			return nil, fmt.Errorf("apply: finish transaction %s: %w (recovery: %v)", tx, err, rbErr)
		}
		return nil, fmt.Errorf("apply: finish transaction %s: %w", tx, err)
	}

	result.CreatedRepos = created
	result.TransactionID = tx
	for _, ch := range changed {
		if ch.Action == ActionCreate {
			result.CreatedPipelines = append(result.CreatedPipelines, ch)
		} else {
			result.UpdatedPipelines = append(result.UpdatedPipelines, ch)
		}
	}
	return result, nil
}

// createRepos creates the named repositories in order, returning the ones
// this call actually created. If a later create fails, the repositories
// already created by this call are removed so no partial repo set remains.
func createRepos(c ApplyClient, names []string) ([]string, error) {
	var created []string
	for _, name := range names {
		if err := c.CreateRepo(name); err != nil {
			if rbErr := rollbackRepos(c, created); rbErr != nil {
				return created, fmt.Errorf("create repository %q: %w (rollback: %v)", name, err, rbErr)
			}
			return created, fmt.Errorf("create repository %q: %w", name, err)
		}
		created = append(created, name)
	}
	return created, nil
}

func rollbackRepos(c ApplyClient, repos []string) error {
	var errs []error
	for i := len(repos) - 1; i >= 0; i-- {
		name := repos[i]
		if err := c.DeleteRepo(name, false); err != nil && !strings.Contains(err.Error(), "not found") {
			errs = append(errs, fmt.Errorf("remove repository %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func abortTransaction(c ApplyClient, tx string) error {
	err := c.DeleteTransaction(tx)
	if err != nil && strings.Contains(err.Error(), "not found") {
		return nil
	}
	return err
}

// verifyPreconditions checks missing secrets and concurrent drift against
// the snapshot the plan was computed from.
func verifyPreconditions(p *Project, plan *Plan, st liveState) error {
	liveSecrets := make(map[string]bool, len(st.secrets))
	for _, s := range st.secrets {
		liveSecrets[s.Name] = true
	}
	var missing []string
	for _, s := range p.Secrets {
		if !liveSecrets[s.Name] {
			missing = append(missing, s.Name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		return &MissingSecretsError{Missing: missing}
	}
	if plan.snapshot == nil {
		return nil
	}
	liveRepos := make(map[string]bool, len(st.repos))
	for _, r := range st.repos {
		liveRepos[r.Name] = true
	}
	livePipes := make(map[string]client.PipelineInfo, len(st.pipelines))
	for _, pi := range st.pipelines {
		livePipes[pi.Name] = pi
	}
	var details []string
	repoNames := make([]string, 0, len(plan.snapshot.repoPresent))
	for name := range plan.snapshot.repoPresent {
		repoNames = append(repoNames, name)
	}
	sort.Strings(repoNames)
	for _, name := range repoNames {
		want := plan.snapshot.repoPresent[name]
		got := liveRepos[name]
		if want != got {
			if got {
				details = append(details, fmt.Sprintf("repository %q now exists (it did not when planned)", name))
			} else {
				details = append(details, fmt.Sprintf("repository %q no longer exists (it existed when planned)", name))
			}
		}
	}
	pipeNames := make([]string, 0, len(plan.snapshot.pipelineVersions))
	for name := range plan.snapshot.pipelineVersions {
		pipeNames = append(pipeNames, name)
	}
	sort.Strings(pipeNames)
	for _, name := range pipeNames {
		wantV := plan.snapshot.pipelineVersions[name]
		live, exists := livePipes[name]
		gotV := 0
		if exists {
			gotV = live.Version
		}
		if wantV != gotV {
			switch {
			case wantV == 0 && exists:
				details = append(details, fmt.Sprintf("pipeline %q was created concurrently", name))
			case wantV != 0 && !exists:
				details = append(details, fmt.Sprintf("pipeline %q was deleted concurrently (planned from version %d)", name, wantV))
			default:
				details = append(details, fmt.Sprintf("pipeline %q changed concurrently: planned from version %d, now version %d", name, wantV, gotV))
			}
			continue
		}
		if exists && live.Transform == nil {
			details = append(details, fmt.Sprintf("pipeline %q is now incomplete", name))
			continue
		}
		if exists {
			wantSpec := plan.snapshot.pipelineSpecs[name]
			gotSpec := canonicalJSON(pipelineFromInfo(live))
			if wantSpec != gotSpec {
				details = append(details, fmt.Sprintf("pipeline %q definition changed concurrently", name))
			}
		}
	}
	if len(details) > 0 {
		return &DriftError{Details: details}
	}
	return nil
}
