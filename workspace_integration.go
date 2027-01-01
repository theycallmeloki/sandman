package main

// Cross-feature workspace integration: read-only environment resolution for
// promotion policies, quotas, retention defaults, and derived environment
// health. Workspace definitions remain authoritative under workspaces/; these
// helpers only resolve ownership and declared per-environment settings. Legacy
// resources with no explicit owner resolve to the implicit default/default
// workspace/environment, preserving existing behavior.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/publication"
	"sandman/internal/retention"
	"sandman/internal/store"
	"sandman/internal/workspace"
)

func defaultWorkspaceOwner() client.WorkspaceOwner {
	return client.WorkspaceOwner{
		Workspace:   client.DefaultWorkspaceName,
		Environment: client.DefaultEnvironmentName,
	}
}

// workspaceSnapshot returns a cached, decoded workspace state snapshot. The
// cache advances when workspace mutations bump runtimeState.workspaceEpoch.
func (d *daemon) workspaceSnapshot() (*workspaceState, error) {
	if d.state == "" {
		return nil, errors.New("workspace state is unavailable")
	}
	rt := d.runtime()
	rt.workspaceReadMu.Lock()
	defer rt.workspaceReadMu.Unlock()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	if rt.workspaceReadState != nil && rt.workspaceReadEpoch == rt.workspaceEpoch {
		return rt.workspaceReadState, nil
	}
	st, err := loadWorkspaceState(d.workspaceStoreDir())
	if err != nil {
		return nil, err
	}
	rt.workspaceReadState = st
	rt.workspaceReadEpoch = rt.workspaceEpoch
	return st, nil
}

// workspaceEnvironmentFor resolves the declared environment for an owner. The
// implicit default workspace/environment resolves to DefaultDefinition's
// default environment.
func workspaceEnvironmentFor(st *workspaceState, owner client.WorkspaceOwner) (client.WorkspaceEnvironment, bool) {
	if st == nil {
		return client.WorkspaceEnvironment{}, false
	}
	rec, ok := st.record(owner.Workspace)
	if !ok {
		return client.WorkspaceEnvironment{}, false
	}
	env, ok := rec.Definition.Environments[owner.Environment]
	if !ok && owner.Workspace == client.DefaultWorkspaceName && owner.Environment == client.DefaultEnvironmentName {
		env, ok = workspace.DefaultDefinition().Environments[client.DefaultEnvironmentName]
	}
	return env, ok
}

// resolvePipelineOwner resolves the explicit or implicit owner of a pipeline.
// Unknown pipelines resolve to default/default for read-only scoping.
func (d *daemon) resolvePipelineOwner(name string) (client.WorkspaceOwner, bool, error) {
	defaultOwner := defaultWorkspaceOwner()
	if d.state == "" || name == "" {
		return defaultOwner, false, nil
	}
	st, err := d.workspaceSnapshot()
	if err != nil {
		return defaultOwner, false, err
	}
	owner, owned, implicit := d.resolveOwnership(st, workspace.OwnershipKindPipeline, name)
	if !owned {
		return defaultOwner, false, nil
	}
	_ = implicit
	return owner, true, nil
}

// resolveRepoOwner resolves the explicit or implicit owner of a repository.
func (d *daemon) resolveRepoOwner(name string) (client.WorkspaceOwner, bool, error) {
	defaultOwner := defaultWorkspaceOwner()
	if d.state == "" || name == "" {
		return defaultOwner, false, nil
	}
	st, err := d.workspaceSnapshot()
	if err != nil {
		return defaultOwner, false, err
	}
	owner, owned, _ := d.resolveOwnership(st, workspace.OwnershipKindRepo, name)
	if !owned {
		return defaultOwner, false, nil
	}
	return owner, true, nil
}

// workspaceEnvironmentForPipeline resolves the owning environment of a
// pipeline. found is false when the owner is implicit default/default or the
// workspace has no declared environment (no environment rules apply).
func (d *daemon) workspaceEnvironmentForPipeline(name string) (client.WorkspaceOwner, client.WorkspaceEnvironment, bool, error) {
	owner, _, err := d.resolvePipelineOwner(name)
	if err != nil {
		return defaultWorkspaceOwner(), client.WorkspaceEnvironment{}, false, err
	}
	st, err := d.workspaceSnapshot()
	if err != nil {
		return owner, client.WorkspaceEnvironment{}, false, err
	}
	env, ok := workspaceEnvironmentFor(st, owner)
	return owner, env, ok, nil
}

// workspaceEnvironmentForRepo resolves the owning environment of a repository.
func (d *daemon) workspaceEnvironmentForRepo(name string) (client.WorkspaceOwner, client.WorkspaceEnvironment, bool, error) {
	owner, _, err := d.resolveRepoOwner(name)
	if err != nil {
		return defaultWorkspaceOwner(), client.WorkspaceEnvironment{}, false, err
	}
	st, err := d.workspaceSnapshot()
	if err != nil {
		return owner, client.WorkspaceEnvironment{}, false, err
	}
	env, ok := workspaceEnvironmentFor(st, owner)
	return owner, env, ok, nil
}

// environmentResources returns the sorted resources associated with one
// environment, including implicit legacy resources for default/default.
func (d *daemon) environmentResources(st *workspaceState, wsName, envName string) (repos, pipelines, deployments []string) {
	repoSet := map[string]bool{}
	pipeSet := map[string]bool{}
	depSet := map[string]bool{}
	env, ok := workspaceEnvironmentFor(st, client.WorkspaceOwner{Workspace: wsName, Environment: envName})
	if ok {
		for _, r := range env.Repos {
			repoSet[r] = true
		}
		for _, p := range env.Pipelines {
			pipeSet[p] = true
		}
		for _, dep := range env.Deployments {
			depSet[dep.Name] = true
			for _, r := range dep.Repos {
				repoSet[r] = true
			}
			for _, p := range dep.Pipelines {
				pipeSet[p] = true
			}
		}
	}
	own := workspace.OwnershipFilter(st.ownership, wsName, envName)
	for name := range own.Repos {
		repoSet[name] = true
	}
	for name := range own.Pipelines {
		pipeSet[name] = true
	}
	for name := range own.Deployments {
		depSet[name] = true
	}
	if wsName == client.DefaultWorkspaceName && envName == client.DefaultEnvironmentName {
		for _, repo := range d.existingRepoNames() {
			if _, explicit := workspace.OwnershipLookup(st.ownership, workspace.OwnershipKindRepo, repo); !explicit {
				repoSet[repo] = true
			}
		}
		for _, pipeline := range d.existingPipelineNames() {
			if _, explicit := workspace.OwnershipLookup(st.ownership, workspace.OwnershipKindPipeline, pipeline); !explicit {
				pipeSet[pipeline] = true
			}
		}
	}
	return sortedBoolSet(repoSet), sortedBoolSet(pipeSet), sortedBoolSet(depSet)
}

// validateDeploymentWorkspaceScope validates an optional workspace/environment
// binding on a deployment request before any transaction is opened.
func (d *daemon) validateDeploymentWorkspaceScope(req client.DeploymentRequest) error {
	if req.Workspace == "" && req.Environment == "" {
		return nil
	}
	if req.Workspace == "" || req.Environment == "" {
		return workspaceStatusErr(400, "invalid_deployment_scope", "workspace and environment must be provided together")
	}
	if !validWorkspaceName(req.Workspace) || !validWorkspaceName(req.Environment) {
		return workspaceStatusErr(400, "invalid_deployment_scope", "workspace and environment must be safe names")
	}
	if req.Workspace == client.DefaultWorkspaceName && req.Environment == client.DefaultEnvironmentName {
		return nil
	}
	st, err := d.workspaceSnapshot()
	if err != nil {
		return err
	}
	rec, ok := st.record(req.Workspace)
	if !ok {
		return workspaceStatusErr(404, "workspace_not_found", "workspace %q not found", req.Workspace)
	}
	env, ok := rec.Definition.Environments[req.Environment]
	if !ok {
		return workspaceStatusErr(404, "environment_not_found", "environment %q not found in workspace %q", req.Environment, req.Workspace)
	}
	if req.Project != "" && len(env.Deployments) > 0 {
		bound := false
		for _, dep := range env.Deployments {
			if dep.Project == req.Project {
				bound = true
				break
			}
		}
		if !bound {
			return workspaceStatusErr(409, "workspace_project_binding_mismatch",
				"environment %q in workspace %q has deployment bindings, none for project %q",
				req.Environment, req.Workspace, req.Project)
		}
	}
	target := client.WorkspaceOwner{Workspace: req.Workspace, Environment: req.Environment}
	for _, repo := range req.Repos {
		if current, ok := workspace.OwnershipLookup(st.ownership, workspace.OwnershipKindRepo, repo); ok && current != target {
			if current.Workspace != client.DefaultWorkspaceName || current.Environment != client.DefaultEnvironmentName {
				return workspaceStatusErr(409, "resource_owned_by_other_environment",
					"repository %q is owned by workspace %q environment %q; ownership is exclusive",
					repo, current.Workspace, current.Environment)
			}
		}
	}
	return nil
}

// assignDeploymentOwnership assigns a finished deployment's created
// repositories and applied pipelines to its target workspace environment.
// Ownership conflicts are refused; the transaction itself has already
// committed and is never rolled back by this metadata update.
func (d *daemon) assignDeploymentOwnership(out *client.DeploymentOutcome) error {
	if out == nil || out.Workspace == "" || out.Environment == "" {
		return nil
	}
	if out.Workspace == client.DefaultWorkspaceName && out.Environment == client.DefaultEnvironmentName {
		return nil
	}
	if !validWorkspaceName(out.Workspace) || !validWorkspaceName(out.Environment) {
		return nil
	}
	rt := d.runtime()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	dir := d.workspaceStoreDir()
	st, err := loadWorkspaceState(dir)
	if err != nil {
		return err
	}
	rec, ok := st.records[out.Workspace]
	if !ok {
		return workspaceStatusErr(404, "workspace_not_found", "workspace %q not found", out.Workspace)
	}
	def := workspace.Normalize(rec.Definition)
	env, ok := def.Environments[out.Environment]
	if !ok {
		return workspaceStatusErr(404, "environment_not_found", "environment %q not found in workspace %q", out.Environment, out.Workspace)
	}
	target := client.WorkspaceOwner{Workspace: out.Workspace, Environment: out.Environment}
	work := workspace.CloneOwnership(st.ownership)
	changed := false
	addRepos := append([]string{}, out.Repos...)
	addRepos = append(addRepos, out.CreatedRepos...)
	for _, repo := range addRepos {
		if _, ok := workspace.OwnershipLookup(st.ownership, workspace.OwnershipKindRepo, repo); ok {
			if current := st.ownership.Repos[repo]; current != target && (current.Workspace != client.DefaultWorkspaceName || current.Environment != client.DefaultEnvironmentName) {
				return workspaceStatusErr(409, "resource_owned_by_other_environment",
					"repository %q is owned by workspace %q environment %q; ownership is exclusive",
					repo, current.Workspace, current.Environment)
			}
		}
		if !containsString(env.Repos, repo) {
			env.Repos = append(env.Repos, repo)
			changed = true
		}
		if st.ownership.Repos[repo] != target {
			workspace.OwnershipSet(&work, workspace.OwnershipKindRepo, repo, target)
			changed = true
		}
	}
	for _, op := range out.Ops {
		if op.Pipeline == "" {
			continue
		}
		if current, ok := workspace.OwnershipLookup(st.ownership, workspace.OwnershipKindPipeline, op.Pipeline); ok && current != target {
			if current.Workspace != client.DefaultWorkspaceName || current.Environment != client.DefaultEnvironmentName {
				return workspaceStatusErr(409, "resource_owned_by_other_environment",
					"pipeline %q is owned by workspace %q environment %q; ownership is exclusive",
					op.Pipeline, current.Workspace, current.Environment)
			}
		}
		if !containsString(env.Pipelines, op.Pipeline) {
			env.Pipelines = append(env.Pipelines, op.Pipeline)
			changed = true
		}
		if st.ownership.Pipelines[op.Pipeline] != target {
			workspace.OwnershipSet(&work, workspace.OwnershipKindPipeline, op.Pipeline, target)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	def.Environments[out.Environment] = env
	def = workspace.Normalize(def)
	if err := workspace.Validate(def); err != nil {
		return workspaceStatusErr(409, "resource_owned_by_other_environment", "%v", err)
	}
	now := store.Now()
	rec.Definition = def
	rec.ContentHash = workspace.CanonicalHash(def)
	rec.Version++
	rec.UpdatedAt = now
	if rec.CreatedAt == "" {
		rec.CreatedAt = now
	}
	if err := writeWorkspaceRecord(dir, rec); err != nil {
		return err
	}
	if err := writeWorkspaceOwnership(dir, work); err != nil {
		return err
	}
	rt.workspaceEpoch++
	return nil
}

func sortedBoolSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// ---- Promotion environment policy ----

func promotionPolicyForEnvironment(owner client.WorkspaceOwner, env client.WorkspaceEnvironment) promotion.DestinationPolicy {
	if env.Policies == nil || env.Policies.Promotion == nil {
		return promotion.DestinationPolicy{}
	}
	p := env.Policies.Promotion
	return promotion.DestinationPolicy{
		Present:          true,
		ValidationPolicy: p.ValidationPolicy,
		AllowEmpty:       p.AllowEmpty,
		AllowOverride:    p.AllowOverride,
		RequireContracts: p.RequireContracts,
		Owner:            owner,
		ApprovalStages:   append([]client.WorkspaceApprovalStage{}, p.ApprovalStages...),
		RiskGates:        append([]client.WorkspaceRiskGate{}, p.RiskGates...),
	}
}

// promotionEnvironmentForRepo resolves the destination environment policy and
// environment name for a repository. Default/unowned repositories carry no
// workspace policy.
func (d *daemon) promotionEnvironmentForRepo(repo string) (owner client.WorkspaceOwner, env client.WorkspaceEnvironment, policy promotion.DestinationPolicy, err error) {
	owner, env, ok, err := d.workspaceEnvironmentForRepo(repo)
	if err != nil {
		return owner, env, policy, err
	}
	if !ok || (owner.Workspace == client.DefaultWorkspaceName && owner.Environment == client.DefaultEnvironmentName) {
		return owner, env, policy, nil
	}
	return owner, env, promotionPolicyForEnvironment(owner, env), nil
}

// protectedBranchForRepo reports whether branch is declared protected by the
// repository's owning environment policy. An explicit allowDirectPushes=true
// policy disables protection.
func (d *daemon) protectedBranchForRepo(repo, branch string) (bool, error) {
	_, env, _, err := d.workspaceEnvironmentForRepo(repo)
	if err != nil {
		return false, err
	}
	if env.Policies == nil || env.Policies.Branches == nil {
		return false, nil
	}
	if p := env.Policies.Branches.AllowDirectPushes; p != nil && *p {
		return false, nil
	}
	for _, protected := range env.Policies.Branches.ProtectedBranches {
		if protected == branch {
			return true, nil
		}
	}
	return false, nil
}

// resolvePromotionEnvironmentPolicy applies the destination environment's
// promotion policy to a request through the pure promotion policy resolver.
// The environment policy supplies defaults and a floor (a require policy
// cannot be weakened to advisory); an explicit override is refused when the
// environment policy requires validation and does not allow overrides.
func (d *daemon) resolvePromotionEnvironmentPolicy(repo, requestedPolicy string, allowEmpty, hasOverride bool) (promotion.PolicyResolution, *promotionAPIError) {
	policy := promotion.DestinationPolicy{}
	if strings.TrimSpace(repo) != "" {
		var err error
		_, _, policy, err = d.promotionEnvironmentForRepo(repo)
		if err != nil {
			return promotion.PolicyResolution{}, promotionErr(500, "internal_error", "resolve workspace environment policy: %v", err)
		}
	}
	res, perr := promotion.ResolveDestinationPolicy(policy, requestedPolicy, allowEmpty, hasOverride)
	if perr != nil {
		switch perr.Code {
		case "promotion_override_not_allowed":
			return promotion.PolicyResolution{}, promotionErr(403, perr.Code,
				"workspace environment policy for repository %q requires validation and does not allow overrides", repo)
		case "invalid_validation_policy":
			return promotion.PolicyResolution{}, promotionErr(400, perr.Code, "%s", perr.Message)
		default:
			return promotion.PolicyResolution{}, promotionErr(400, perr.Code, "%s", perr.Message)
		}
	}
	return res, nil
}

// ---- Retention environment defaults ----

// tightenRetention applies an environment declaration as a tighter bound
// beneath the daemon's configured ceiling. Zero daemon values keep the
// category disabled; an environment value never extends past the ceiling.
func tightenRetention(base time.Duration, raw string) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return base, nil
	}
	if raw == "0" {
		return 0, nil
	}
	env, err := time.ParseDuration(raw)
	if err != nil || env < 0 {
		return base, fmt.Errorf("invalid workspace retention duration %q", raw)
	}
	if base <= 0 {
		return base, nil
	}
	if env <= 0 {
		return 0, nil
	}
	if env < base {
		return env, nil
	}
	return base, nil
}

// retentionPolicyForEnvironment overlays declared environment retention onto
// the daemon base policy, bounded by daemon ceilings.
func retentionPolicyForEnvironment(base retention.Policy, env client.WorkspaceEnvironment) (retention.Policy, error) {
	if env.Retention == nil {
		return base, nil
	}
	out := base
	var err error
	if out.JobScratch, err = tightenRetention(base.JobScratch, env.Retention.JobScratch); err != nil {
		return base, err
	}
	if out.JobViews, err = tightenRetention(base.JobViews, env.Retention.JobViews); err != nil {
		return base, err
	}
	if out.Logs, err = tightenRetention(base.Logs, env.Retention.Logs); err != nil {
		return base, err
	}
	if out.Deliveries, err = tightenRetention(base.Deliveries, env.Retention.TerminalDeliveries); err != nil {
		return base, err
	}
	if env.Retention.Events != nil && strings.TrimSpace(env.Retention.Events.DeliveryRetention) != "" {
		if out.Deliveries, err = tightenRetention(out.Deliveries, env.Retention.Events.DeliveryRetention); err != nil {
			return base, err
		}
	}
	return out, nil
}

// retentionPolicyForJob resolves a job's owning environment retention policy.
func (d *daemon) retentionPolicyForJob(j client.Job) retention.Policy {
	base := d.retentionPolicy()
	if d.state == "" || j.Pipeline == "" {
		return base
	}
	_, env, ok, err := d.workspaceEnvironmentForPipeline(j.Pipeline)
	if err != nil || !ok {
		return base
	}
	out, err := retentionPolicyForEnvironment(base, env)
	if err != nil {
		return base
	}
	return out
}

// retentionPolicyForDelivery resolves a delivery record's repository owner
// environment retention policy.
func (d *daemon) retentionPolicyForDelivery(rec publication.Record) retention.Policy {
	base := d.retentionPolicy()
	if d.state == "" || rec.Repo == "" {
		return base
	}
	_, env, ok, err := d.workspaceEnvironmentForRepo(rec.Repo)
	if err != nil || !ok {
		return base
	}
	out, err := retentionPolicyForEnvironment(base, env)
	if err != nil {
		return base
	}
	return out
}

// ---- Derived environment health ----

// workspaceEnvironmentHealth builds the read-only derived health view for one
// workspace environment. It filters the daemon health components by the
// environment's owned resources and never includes another environment's
// pipeline names, secrets, or host paths.
func (d *daemon) workspaceEnvironmentHealth(wsName, envName string, now time.Time) (client.WorkspaceEnvironmentHealth, error) {
	if !validWorkspaceName(wsName) || !validWorkspaceName(envName) {
		return client.WorkspaceEnvironmentHealth{}, workspaceStatusErr(400, "invalid_workspace_name", "invalid workspace or environment name")
	}
	if d.state == "" {
		return client.WorkspaceEnvironmentHealth{}, workspaceStatusErr(500, "internal_error", "workspace state is unavailable")
	}
	st, err := d.workspaceSnapshot()
	if err != nil {
		return client.WorkspaceEnvironmentHealth{}, err
	}
	rec, ok := st.record(wsName)
	if !ok {
		return client.WorkspaceEnvironmentHealth{}, workspaceStatusErr(404, "workspace_not_found", "workspace %q not found", wsName)
	}
	env, ok := rec.Definition.Environments[envName]
	if !ok {
		return client.WorkspaceEnvironmentHealth{}, workspaceStatusErr(404, "environment_not_found", "environment %q not found in workspace %q", envName, wsName)
	}
	repos, pipelines, deployments := d.environmentResources(st, wsName, envName)
	ownedPipelines := stringSet(pipelines)
	ownedRepos := stringSet(repos)

	enabled := true
	owner := "platform-on-call"
	runbook := ""
	queueWarning := int64(300)
	queueCritical := int64(1800)
	failureThreshold := 0
	checkDisk := true
	if env.Health != nil {
		if env.Health.Enabled != nil {
			enabled = *env.Health.Enabled
		}
		if env.Health.Owner != "" {
			owner = env.Health.Owner
		}
		if env.Health.Runbook != "" {
			runbook = env.Health.Runbook
		}
		if env.Health.QueueAgeWarningSeconds > 0 {
			queueWarning = int64(env.Health.QueueAgeWarningSeconds)
		}
		if env.Health.QueueAgeCriticalSeconds > 0 {
			queueCritical = int64(env.Health.QueueAgeCriticalSeconds)
		}
		failureThreshold = env.Health.PipelineFailureThreshold
		if env.Health.CheckDiskPressure != nil {
			checkDisk = *env.Health.CheckDiskPressure
		}
	}
	_ = repos
	_ = deployments

	out := client.WorkspaceEnvironmentHealth{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Workspace:     wsName,
		Environment:   envName,
		Kind:          env.Kind,
		Enabled:       enabled,
		Owner:         owner,
		Runbook:       runbook,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Status:        client.HealthStatusHealthy,
		Scope: client.WorkspaceHealthScope{
			Workspace:    wsName,
			Environment:  envName,
			Repositories: repos,
			Pipelines:    pipelines,
			Deployments:  deployments,
		},
		Pipelines: client.PipelinesHealth{Failing: []string{}, QualityFailing: []string{}},
		Queue:     client.QueueHealth{Known: true},
		Alerts:    []client.HealthAlert{},
		Issues:    []client.HealthIssue{},
	}
	base, err := d.healthReport(now)
	if err != nil {
		return client.WorkspaceEnvironmentHealth{}, err
	}
	out.Pipelines = d.collectEnvironmentPipelineHealth(ownedPipelines)
	out.Queue = d.collectEnvironmentQueueHealth(now, ownedPipelines)
	commitPending, triggerPending, oldest := d.collectEnvironmentDeliveryHealth(now, ownedRepos, ownedPipelines)
	out.PendingCommitDeliveries = commitPending
	out.PendingTriggerDeliveries = triggerPending
	out.PendingDeliveries = commitPending + triggerPending
	out.OldestUndeliveredRevision = oldest
	out.Storage = base.Storage
	out.DiskPressureState = base.DiskPressureState
	out.AdmissionsPaused = base.AdmissionsPaused
	if qst, qerr := d.quotaStatus(); qerr == nil {
		out.QuotaEnabled = qst.Enabled
		for _, aj := range qst.ActiveJobs {
			if aj.Workspace == wsName && aj.Environment == envName {
				out.QuotaActiveJobs++
			}
		}
		for _, wj := range qst.WaitingJobs {
			if wj.Workspace == wsName && wj.Environment == envName {
				out.QuotaWaitingJobs++
			}
		}
	}
	out.PolicyWarnings = environmentPolicyWarnings(env)
	out.Approvals = d.approvalHealthForEnvironment(wsName, envName, now)
	if out.Approvals != nil && len(out.Approvals.PolicyWarnings) > 0 {
		out.PolicyWarnings = append(out.PolicyWarnings, out.Approvals.PolicyWarnings...)
	}
	sort.Strings(out.PolicyWarnings)
	if !enabled {
		return out, nil
	}
	out.Alerts = environmentAlerts(wsName, envName, owner, runbook, out, queueWarning, queueCritical, failureThreshold, checkDisk, base)
	out.Issues = environmentIssues(out.Alerts)
	out.Status = environmentHealthStatus(out.Alerts)
	return out, nil
}

func stringSet(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}
	return out
}

func validWorkspaceName(name string) bool { return store.ValidName(name) }

func environmentPolicyWarnings(env client.WorkspaceEnvironment) []string {
	var warnings []string
	if env.Policies != nil {
		if env.Policies.Promotion != nil {
			switch env.Policies.Promotion.ValidationPolicy {
			case "advisory":
				warnings = append(warnings, "promotion validation policy is advisory")
			}
			if env.Policies.Promotion.AllowOverride {
				warnings = append(warnings, "promotion overrides are allowed")
			}
		}
		if env.Policies.Branches != nil && env.Policies.Branches.AllowDirectPushes != nil && *env.Policies.Branches.AllowDirectPushes {
			warnings = append(warnings, "direct pushes are allowed")
		}
	}
	if env.Quotas != nil && env.Quotas.Enabled != nil && !*env.Quotas.Enabled {
		warnings = append(warnings, "environment quota declaration is disabled")
	}
	if env.Health != nil && env.Health.Enabled != nil && !*env.Health.Enabled {
		warnings = append(warnings, "environment health is disabled")
	}
	sort.Strings(warnings)
	return warnings
}

func (d *daemon) collectEnvironmentPipelineHealth(owned map[string]bool) client.PipelinesHealth {
	out := client.PipelinesHealth{Failing: []string{}, QualityFailing: []string{}}
	dir := filepath.Join(d.state, "pipelines")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	failing := []string{}
	qualityFailing := []string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		if !owned[name] {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		var rec pipelineRec
		if err != nil || json.Unmarshal(b, &rec) != nil {
			out.Total++
			out.Other++
			failing = append(failing, name)
			continue
		}
		if rec.Pipeline.Name != "" {
			name = rec.Pipeline.Name
		}
		if !owned[name] {
			continue
		}
		out.Total++
		if q := rec.LastQuality; q != nil {
			switch q.State {
			case client.QualityStateQuarantined:
				out.Quarantined++
			case client.QualityStateFailed, client.QualityStateQuarantineFailed, client.QualityStateUnavailable:
				out.QualityFailed++
				qualityFailing = append(qualityFailing, name)
			}
		}
		if rec.Stopped {
			out.Stopped++
			continue
		}
		switch rec.State {
		case stateRunning:
			out.Running++
		case stateFailure:
			out.Failed++
			failing = append(failing, name)
		case stateCrashed:
			out.Crashed++
			failing = append(failing, name)
		case stateStandby:
			out.Standby++
		case statePaused:
			out.Paused++
		default:
			out.Other++
		}
	}
	sort.Strings(failing)
	sort.Strings(qualityFailing)
	out.Failing = failing
	out.QualityFailing = qualityFailing
	return out
}

func (d *daemon) collectEnvironmentQueueHealth(now time.Time, owned map[string]bool) client.QueueHealth {
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	sort.Strings(ids)
	q := client.QueueHealth{Known: true}
	var oldest int64 = -1
	for _, id := range ids {
		rec, err := d.loadJobRec(id)
		if err != nil || rec.State != stateQueued || !owned[rec.Pipeline] {
			continue
		}
		q.Queued++
		if t, ok := parseHealthTime(rec.Started); ok {
			age := ageSeconds(now, t)
			if oldest < 0 || age > oldest {
				oldest = age
			}
		}
	}
	if oldest >= 0 {
		v := oldest
		q.OldestAgeSeconds = &v
	}
	return q
}

func (d *daemon) collectEnvironmentDeliveryHealth(now time.Time, ownedRepos, ownedPipelines map[string]bool) (int, int, *client.UndeliveredRevision) {
	commitPending := 0
	triggerPending := 0
	var best *undeliveredCandidate
	consider := func(cand undeliveredCandidate) {
		if best == nil {
			best = &cand
			return
		}
		if !cand.at.IsZero() && (best.at.IsZero() || cand.at.Before(best.at)) {
			best = &cand
		} else if best.at.IsZero() && cand.at.IsZero() && cand.rev.CreatedAt < best.rev.CreatedAt {
			best = &cand
		}
	}
	for _, rec := range d.unresolvedCommitDeliveries() {
		if rec.State != deliveryPending && rec.State != deliveryDelivering {
			continue
		}
		if !ownedRepos[rec.Repo] {
			continue
		}
		commitPending++
		created := rec.CreatedAt
		if created == "" {
			if info, err := os.Stat(d.deliveryPath(rec.Key)); err == nil {
				created = info.ModTime().UTC().Format(time.RFC3339Nano)
			}
		}
		t, _ := parseHealthTime(created)
		consider(undeliveredCandidate{
			rev: client.UndeliveredRevision{
				Kind:       "commit",
				Repo:       rec.Repo,
				Branch:     rec.Branch,
				CommitID:   rec.CommitID,
				DeliveryID: rec.Key,
				CreatedAt:  created,
			},
			at: t,
		})
	}
	if recs, err := d.allTriggerDeliveriesChecked(); err == nil {
		for _, rec := range recs {
			if !ownedPipelines[rec.Pipeline] {
				continue
			}
			triggerPending++
			created := ""
			if info, err := os.Stat(d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID)); err == nil {
				created = info.ModTime().UTC().Format(time.RFC3339Nano)
			}
			t, _ := parseHealthTime(created)
			consider(undeliveredCandidate{
				rev: client.UndeliveredRevision{
					Kind:       "trigger",
					Repo:       rec.Repo,
					Branch:     rec.SourceBranch,
					CommitID:   rec.Source,
					DeliveryID: rec.ID,
					CreatedAt:  created,
				},
				at: t,
			})
		}
	}
	var oldest *client.UndeliveredRevision
	if best != nil {
		age := ageSeconds(now, best.at)
		rev := best.rev
		rev.AgeSeconds = age
		oldest = &rev
	}
	return commitPending, triggerPending, oldest
}

func environmentAlerts(wsName, envName, owner, runbook string, rep client.WorkspaceEnvironmentHealth, queueWarning, queueCritical int64, failureThreshold int, checkDisk bool, base client.HealthReport) []client.HealthAlert {
	prefix := envName + "/"
	out := make([]client.HealthAlert, 0, len(base.Alerts))
	for _, a := range base.Alerts {
		alert := a
		alert.Code = prefix + a.Code
		if owner != "" {
			alert.Owner = owner
		}
		if runbook != "" {
			alert.Runbook = runbook
		}
		switch a.Code {
		case "queue_age":
			alert.Status = envQueueStatus(rep.Queue, queueWarning, queueCritical)
			alert.Severity = alertSeverity(alert.Status)
			switch alert.Status {
			case client.AlertStatusHealthy:
				if rep.Queue.Queued == 0 {
					alert.Reason = "no queued jobs in environment " + envName
				} else {
					age := int64(0)
					if rep.Queue.OldestAgeSeconds != nil {
						age = *rep.Queue.OldestAgeSeconds
					}
					alert.Reason = fmt.Sprintf("%d queued job(s); oldest waiting %s", rep.Queue.Queued, formattedDuration(age))
				}
			default:
				age := int64(0)
				if rep.Queue.OldestAgeSeconds != nil {
					age = *rep.Queue.OldestAgeSeconds
				}
				alert.Reason = fmt.Sprintf("%d queued job(s); oldest waiting %s (warning %s, critical %s)",
					rep.Queue.Queued, formattedDuration(age), formattedDuration(queueWarning), formattedDuration(queueCritical))
			}
		case "failed_chain":
			alert.Status = envFailedChainStatus(rep.Pipelines, failureThreshold)
			alert.Severity = alertSeverity(alert.Status)
			if alert.Status == client.AlertStatusHealthy {
				alert.Reason = "no failed or crashed pipelines in environment " + envName
			} else {
				alert.Reason = fmt.Sprintf("%d failed/crashed pipeline(s): %s",
					rep.Pipelines.Failed+rep.Pipelines.Crashed, alertNameList(rep.Pipelines.Failing))
			}
		case "quota_waiting":
			// Recompute quota waiting status from this environment's filtered
			// quota waiters rather than the daemon-wide count.
			if rep.QuotaWaitingJobs == 0 {
				alert.Status = client.AlertStatusHealthy
				alert.Severity = alertSeverity(alert.Status)
				alert.Reason = "no jobs waiting on quotas in environment " + envName
			} else {
				alert.Status = client.AlertStatusWarning
				alert.Severity = alertSeverity(alert.Status)
				alert.Reason = fmt.Sprintf("%d job(s) waiting on quotas in environment %s", rep.QuotaWaitingJobs, envName)
			}
		case "storage_pressure", "inode_pressure", "disk_pressure_admissions_paused":
			if !checkDisk {
				alert.Status = client.AlertStatusHealthy
				alert.Severity = client.AlertSeverityInfo
				alert.Reason = "disk pressure checks disabled by environment policy"
			}
		}
		out = append(out, alert)
	}
	if rep.Approvals != nil && rep.Approvals.Pending > 0 {
		reason := fmt.Sprintf("%d pending approval request(s)", rep.Approvals.Pending)
		if rep.Approvals.OldestPendingAgeSeconds != nil {
			reason += "; oldest pending " + formattedDuration(*rep.Approvals.OldestPendingAgeSeconds)
		}
		out = append(out, client.HealthAlert{
			Code:     prefix + "approvals_pending",
			Title:    "Pending approvals",
			Status:   client.AlertStatusWarning,
			Severity: client.AlertSeverityWarning,
			Reason:   reason,
			Owner:    owner,
			Runbook:  runbook,
		})
	}
	return out
}

func envQueueStatus(q client.QueueHealth, warning, critical int64) string {
	if !q.Known {
		return client.AlertStatusUnknown
	}
	if q.Queued == 0 || q.OldestAgeSeconds == nil {
		return client.AlertStatusHealthy
	}
	age := *q.OldestAgeSeconds
	switch {
	case age >= critical:
		return client.AlertStatusCritical
	case age >= warning:
		return client.AlertStatusWarning
	default:
		return client.AlertStatusHealthy
	}
}

func envFailedChainStatus(p client.PipelinesHealth, threshold int) string {
	failed := p.Failed + p.Crashed
	if n := len(p.Failing); n > failed {
		failed = n
	}
	if failed == 0 {
		return client.AlertStatusHealthy
	}
	if threshold > 0 {
		if failed >= threshold*2 || p.Crashed > 0 {
			return client.AlertStatusCritical
		}
		return client.AlertStatusWarning
	}
	if p.Crashed > 0 || failed > 1 {
		return client.AlertStatusCritical
	}
	return client.AlertStatusWarning
}

func environmentIssues(alerts []client.HealthAlert) []client.HealthIssue {
	issues := []client.HealthIssue{}
	for _, a := range alerts {
		switch a.Status {
		case client.AlertStatusCritical:
			issues = append(issues, client.HealthIssue{Severity: "critical", Code: a.Code, Message: a.Reason})
		case client.AlertStatusWarning:
			issues = append(issues, client.HealthIssue{Severity: "warning", Code: a.Code, Message: a.Reason})
		}
	}
	return issues
}

func environmentHealthStatus(alerts []client.HealthAlert) string {
	status := client.HealthStatusHealthy
	for _, a := range alerts {
		switch a.Status {
		case client.AlertStatusCritical:
			return client.HealthStatusCritical
		case client.AlertStatusWarning:
			status = client.HealthStatusDegraded
		}
	}
	return status
}
