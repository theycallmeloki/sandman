package main

// Resource quotas: durable fleet/project/pipeline limits for CPU, memory,
// disk, concurrency, and GPUs, with admission refusal or queueing, persisted
// active reservations, restart reconciliation, override priority rules, and
// structured diagnostics. Admission is evaluated centrally before a job
// acquires its per-pipeline gate; reservations are released by the job's
// deferred cleanup on every terminal path.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sandman/client"
)

const (
	quotaDirName         = "quotas"
	quotaConfigFileName  = "config.json"
	quotaStateFileName   = "state.json"
	quotaAdmissionRefuse = "refuse"
	quotaAdmissionQueue  = "queue"
)

var errQuotaWaitCancelled = errors.New("quota queue wait cancelled")

// quotaExceededError carries the structured refusal decision; the job
// record persists Decision, and the error string names the limiting scope
// and dimension for humans.
type quotaExceededError struct {
	Decision *client.JobQuotaDecision
}

func (e *quotaExceededError) Error() string {
	if e == nil || e.Decision == nil || len(e.Decision.Diagnostics) == 0 {
		return "quota_exceeded"
	}
	d := e.Decision.Diagnostics[0]
	scope := d.Scope
	if d.Name != "" {
		scope += "/" + d.Name
	}
	return fmt.Sprintf("quota_exceeded: %s limit %s=%d exceeded by %s request %d (current usage %d, admission=%s)",
		scope, d.Dimension, d.Limit, "job", d.Requested, d.Usage, d.Admission)
}

type quotaReservation struct {
	JobID       string `json:"jobId"`
	Pipeline    string `json:"pipeline"`
	Project     string `json:"project,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	Environment string `json:"environment,omitempty"`
	CPUMillis   int64  `json:"cpuMillis,omitempty"`
	MemoryBytes int64  `json:"memoryBytes,omitempty"`
	DiskBytes   int64  `json:"diskBytes,omitempty"`
	GPUs        int    `json:"gpus,omitempty"`
	StartedAt   string `json:"startedAt"`
}

type quotaStateFile struct {
	SchemaVersion int                         `json:"schemaVersion"`
	Active        map[string]quotaReservation `json:"active"`
}

type quotaWaiter struct {
	JobID       string
	Pipeline    string
	Project     string
	Workspace   string
	Environment string
	Reason      string
}

// quotaEnvironmentScope carries the workspace/environment quota declaration
// resolved for one pipeline admission or status evaluation.
type quotaEnvironmentScope struct {
	Workspace        string
	Environment      string
	Enabled          bool
	DefaultAdmission string
	Limits           *client.QuotaLimits
	Overrides        []client.QuotaOverride
}

type quotaManager struct {
	mu      sync.Mutex
	dir     string
	cfg     client.QuotaConfig
	active  map[string]quotaReservation
	waiters map[string]quotaWaiter
	waitCh  chan struct{}
	now     func() time.Time
}

func defaultQuotaConfig() client.QuotaConfig {
	return client.QuotaConfig{
		SchemaVersion:    client.QuotaSchemaVersion,
		DefaultAdmission: quotaAdmissionRefuse,
	}
}

func (m *quotaManager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (d *daemon) quotaManager() (*quotaManager, error) {
	rt := d.runtime()
	rt.quotaInitMu.Lock()
	defer rt.quotaInitMu.Unlock()
	if rt.quotaMgr != nil {
		return rt.quotaMgr, nil
	}
	m := &quotaManager{
		dir:     filepath.Join(d.state, quotaDirName),
		cfg:     defaultQuotaConfig(),
		active:  map[string]quotaReservation{},
		waiters: map[string]quotaWaiter{},
		waitCh:  make(chan struct{}),
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, quotaConfigFileName)); err == nil {
		var cfg client.QuotaConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("quotas config: %w", err)
		}
		if err := validateQuotaConfig(&cfg); err != nil {
			return nil, fmt.Errorf("quotas config: %w", err)
		}
		m.cfg = cfg
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("quotas config: %w", err)
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, quotaStateFileName)); err == nil {
		var st quotaStateFile
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("quotas state: %w", err)
		}
		for id, res := range st.Active {
			if res.JobID == "" {
				res.JobID = id
			}
			if d.quotaReservationJobActive(res.JobID) {
				if res.Workspace == "" {
					if owner, _, err := d.resolvePipelineOwner(res.Pipeline); err == nil && owner.Workspace != "" {
						res.Workspace = owner.Workspace
						res.Environment = owner.Environment
					}
				}
				m.active[res.JobID] = res
			}
		}
		if len(m.active) != len(st.Active) {
			if err := m.saveStateLocked(); err != nil {
				return nil, fmt.Errorf("quotas state reconcile: %w", err)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("quotas state: %w", err)
	}
	rt.quotaMgr = m
	return m, nil
}

// quotaReservationJobActive reports whether a persisted reservation belongs
// to a job that is still queued/running on disk. Terminal or missing jobs
// release their reservations on restart; a job record decode failure is
// treated as inactive so a corrupt terminal record cannot leak capacity.
func (d *daemon) quotaReservationJobActive(id string) bool {
	raw, err := os.ReadFile(filepath.Join(d.state, "jobs", id, "job.json"))
	if err != nil {
		return false
	}
	var rec struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return false
	}
	return rec.State == stateQueued || rec.State == stateRunning
}

func writeStateJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (m *quotaManager) saveStateLocked() error {
	st := quotaStateFile{SchemaVersion: client.QuotaSchemaVersion, Active: map[string]quotaReservation{}}
	for id, res := range m.active {
		st.Active[id] = res
	}
	return writeStateJSONAtomic(filepath.Join(m.dir, quotaStateFileName), st)
}

func (m *quotaManager) saveConfigLocked() error {
	return writeStateJSONAtomic(filepath.Join(m.dir, quotaConfigFileName), m.cfg)
}

func (m *quotaManager) broadcastLocked() {
	if m.waitCh == nil {
		m.waitCh = make(chan struct{})
		return
	}
	close(m.waitCh)
	m.waitCh = make(chan struct{})
}

func validateQuotaLimits(name string, l client.QuotaLimits) error {
	if l.CPUMillis < 0 || l.MemoryBytes < 0 || l.DiskBytes < 0 || l.Concurrency < 0 || l.GPUs < 0 {
		return fmt.Errorf("%s: quota limits must be non-negative", name)
	}
	switch l.Admission {
	case "", quotaAdmissionRefuse, quotaAdmissionQueue:
	default:
		return fmt.Errorf("%s.admission: must be %q or %q", name, quotaAdmissionRefuse, quotaAdmissionQueue)
	}
	return nil
}

func validateQuotaScopeName(kind, name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("%s name must be non-empty", kind)
	}
	if name != strings.TrimSpace(name) {
		return fmt.Errorf("%s name %q has leading/trailing whitespace", kind, name)
	}
	if strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return fmt.Errorf("%s name %q is not a safe name", kind, name)
	}
	return nil
}

func validateQuotaEnvironmentName(name string) error {
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return fmt.Errorf("environment name %q must be workspace/environment", name)
	}
	if err := validateQuotaScopeName("workspace", parts[0]); err != nil {
		return err
	}
	return validateQuotaScopeName("environment", parts[1])
}

func validateQuotaConfig(cfg *client.QuotaConfig) error {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.QuotaSchemaVersion
	}
	if cfg.SchemaVersion != client.QuotaSchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", cfg.SchemaVersion, client.QuotaSchemaVersion)
	}
	if cfg.DefaultAdmission == "" {
		cfg.DefaultAdmission = quotaAdmissionRefuse
	}
	switch cfg.DefaultAdmission {
	case quotaAdmissionRefuse, quotaAdmissionQueue:
	default:
		return fmt.Errorf("defaultAdmission: must be %q or %q", quotaAdmissionRefuse, quotaAdmissionQueue)
	}
	if err := validateQuotaLimits("fleet", cfg.Fleet); err != nil {
		return err
	}
	for name, l := range cfg.Projects {
		if err := validateQuotaScopeName("project", name); err != nil {
			return err
		}
		if err := validateQuotaLimits("projects."+name, l); err != nil {
			return err
		}
	}
	for name, l := range cfg.Pipelines {
		if err := validateQuotaScopeName("pipeline", name); err != nil {
			return err
		}
		if err := validateQuotaLimits("pipelines."+name, l); err != nil {
			return err
		}
	}
	for name, l := range cfg.Workspaces {
		if err := validateQuotaScopeName("workspace", name); err != nil {
			return err
		}
		if err := validateQuotaLimits("workspaces."+name, l); err != nil {
			return err
		}
	}
	for name, l := range cfg.Environments {
		if err := validateQuotaEnvironmentName(name); err != nil {
			return err
		}
		if err := validateQuotaLimits("environments."+name, l); err != nil {
			return err
		}
	}
	for i, o := range cfg.Overrides {
		label := fmt.Sprintf("overrides[%d]", i)
		switch o.Scope {
		case "fleet":
			if o.Name != "" {
				return fmt.Errorf("%s: fleet override must not set name", label)
			}
		case "project", "pipeline", "workspace":
			if err := validateQuotaScopeName(o.Scope, o.Name); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		case "environment":
			if err := validateQuotaEnvironmentName(o.Name); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		default:
			return fmt.Errorf("%s.scope: must be fleet, workspace, environment, project, or pipeline", label)
		}
		if o.Priority < 0 {
			return fmt.Errorf("%s.priority: must be non-negative", label)
		}
		if err := validateQuotaLimits(label+".limits", o.Limits); err != nil {
			return err
		}
	}
	return nil
}

func quotaScopeRank(scope string) int {
	switch scope {
	case "pipeline":
		return 5
	case "project":
		return 4
	case "environment":
		return 3
	case "workspace":
		return 2
	case "fleet":
		return 1
	default:
		return 0
	}
}

// effectiveLimits resolves one scope's limits: the configured scope limits
// replaced by the highest-priority matching override (ties prefer the more
// specific scope; overrides of one scope replace that scope's limits, with
// zero dimensions unlimited).
func (m *quotaManager) effectiveLimitsLocked(scope, name string) (client.QuotaLimits, bool) {
	return m.effectiveLimitsForLocked(scope, name, nil)
}

func quotaLimitsFromWorkspace(l client.WorkspaceQuotaLimits) client.QuotaLimits {
	return client.QuotaLimits{
		CPUMillis: l.CPUMillis, MemoryBytes: l.MemoryBytes, DiskBytes: l.DiskBytes,
		Concurrency: l.Concurrency, GPUs: l.GPUs, Admission: l.Admission,
	}
}

func quotaOverridesFromWorkspace(overrides []client.WorkspaceQuotaOverride) []client.QuotaOverride {
	out := make([]client.QuotaOverride, 0, len(overrides))
	for _, o := range overrides {
		out = append(out, client.QuotaOverride{
			Scope: o.Scope, Name: o.Name, Priority: o.Priority,
			Limits: quotaLimitsFromWorkspace(o.Limits), Reason: o.Reason,
		})
	}
	return out
}

func (m *quotaManager) effectiveLimitsForLocked(scope, name string, envScope *quotaEnvironmentScope) (client.QuotaLimits, bool) {
	var limits client.QuotaLimits
	exists := false
	switch scope {
	case "fleet":
		limits, exists = m.cfg.Fleet, true
	case "workspace":
		if l, ok := m.cfg.Workspaces[name]; ok {
			limits, exists = l, true
		}
	case "environment":
		if l, ok := m.cfg.Environments[name]; ok {
			limits, exists = l, true
		}
		if envScope != nil && envScope.Enabled && envScope.Limits != nil &&
			envScope.Workspace+"/"+envScope.Environment == name {
			limits, exists = *envScope.Limits, true
		}
	case "project":
		if l, ok := m.cfg.Projects[name]; ok {
			limits, exists = l, true
		}
	case "pipeline":
		if l, ok := m.cfg.Pipelines[name]; ok {
			limits, exists = l, true
		}
	}
	bestPriority := -1
	bestRank := -1
	bestEnv := false
	consider := func(o client.QuotaOverride, fromEnv bool) {
		if o.Scope != scope {
			return
		}
		if scope != "fleet" && o.Name != name {
			return
		}
		rank := quotaScopeRank(o.Scope)
		better := o.Priority > bestPriority ||
			(o.Priority == bestPriority && rank > bestRank) ||
			(o.Priority == bestPriority && rank == bestRank && fromEnv && !bestEnv)
		if better {
			limits, exists = o.Limits, true
			bestPriority, bestRank, bestEnv = o.Priority, rank, fromEnv
		}
	}
	for _, o := range m.cfg.Overrides {
		consider(o, false)
	}
	if envScope != nil && envScope.Enabled {
		for _, o := range envScope.Overrides {
			consider(o, true)
		}
	}
	return limits, exists
}

type quotaRequest struct {
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
	GPUs        int
}

func quotaRequestForPipeline(pl pipelineRec) quotaRequest {
	var req quotaRequest
	par := 1
	if pl.Pipeline.Parallelism != nil && pl.Pipeline.Parallelism.Constant > 0 {
		par = pl.Pipeline.Parallelism.Constant
	}
	if tr := pl.Pipeline.Transform; tr != nil {
		if rr := tr.ResourceRequests; rr != nil {
			if rr.CPU > 0 {
				req.CPUMillis = int64(math.Round(rr.CPU * 1000))
			}
			req.MemoryBytes = parsePlacementByteSize(rr.Memory)
			req.DiskBytes = parsePlacementByteSize(rr.Disk)
			req.GPUs = maxInt(rr.GPU, 0) * par
		}
		if rl := tr.ResourceLimits; rl != nil {
			if req.CPUMillis == 0 && rl.CPU > 0 {
				req.CPUMillis = int64(math.Round(rl.CPU * 1000))
			}
			if req.MemoryBytes == 0 {
				req.MemoryBytes = parsePlacementByteSize(rl.Memory)
			}
		}
	}
	return req
}

func quotaUsageAdd(u *client.QuotaUsage, cpuMillis, memoryBytes, diskBytes int64, gpus int) {
	u.CPUMillis += cpuMillis
	u.MemoryBytes += memoryBytes
	u.DiskBytes += diskBytes
	u.Concurrency++
	u.GPUs += gpus
}

func quotaUsageForActive(active map[string]quotaReservation, pipeline, project string, fleet bool) client.QuotaUsage {
	return quotaUsageForActiveFiltered(active, func(res quotaReservation) bool {
		switch {
		case fleet:
			return true
		case pipeline != "":
			return res.Pipeline == pipeline
		case project != "":
			return res.Project == project
		default:
			return false
		}
	})
}

func quotaUsageForActiveFiltered(active map[string]quotaReservation, keep func(quotaReservation) bool) client.QuotaUsage {
	var u client.QuotaUsage
	for _, res := range active {
		if keep != nil && !keep(res) {
			continue
		}
		quotaUsageAdd(&u, res.CPUMillis, res.MemoryBytes, res.DiskBytes, res.GPUs)
	}
	return u
}

// quotaEnvironmentScopeForPipeline resolves the workspace/environment quota
// declaration for a pipeline's owner. Only an explicitly enabled environment
// quota declaration contributes limits/overrides.
func (d *daemon) quotaEnvironmentScopeForPipeline(pipeline string) quotaEnvironmentScope {
	owner, env, ok, err := d.workspaceEnvironmentForPipeline(pipeline)
	scope := quotaEnvironmentScope{Workspace: owner.Workspace, Environment: owner.Environment}
	if err != nil || !ok || env.Quotas == nil {
		return scope
	}
	q := env.Quotas
	if q.Enabled != nil && !*q.Enabled {
		return scope
	}
	scope.Enabled = true
	scope.DefaultAdmission = q.DefaultAdmission
	if q.Limits != nil {
		limits := quotaLimitsFromWorkspace(*q.Limits)
		scope.Limits = &limits
	}
	scope.Overrides = quotaOverridesFromWorkspace(q.Overrides)
	for i := range scope.Overrides {
		if scope.Overrides[i].Scope == "environment" && scope.Workspace != "" {
			scope.Overrides[i].Name = scope.Workspace + "/" + scope.Overrides[i].Name
		}
	}
	return scope
}

func quotaAdmissionForLimits(l client.QuotaLimits, fallback string) string {
	if l.Admission != "" {
		return l.Admission
	}
	if fallback == "" {
		return quotaAdmissionRefuse
	}
	return fallback
}

func quotaDiagnosticsForLimits(scope, name string, limits client.QuotaLimits, usage client.QuotaUsage, add quotaRequest, fallbackAdmission string) []client.QuotaDiagnostic {
	admission := quotaAdmissionForLimits(limits, fallbackAdmission)
	var out []client.QuotaDiagnostic
	check := func(dim string, limit, current, requested int64) {
		if limit > 0 && current+requested > limit {
			out = append(out, client.QuotaDiagnostic{
				Scope: scope, Name: name, Dimension: dim, Limit: limit, Usage: current, Requested: requested,
				Admission: admission,
				Message:   fmt.Sprintf("%s quota limit %d exceeded: current usage %d + request %d", dim, limit, current, requested),
			})
		}
	}
	check("cpuMillis", limits.CPUMillis, usage.CPUMillis, add.CPUMillis)
	check("memoryBytes", limits.MemoryBytes, usage.MemoryBytes, add.MemoryBytes)
	check("diskBytes", limits.DiskBytes, usage.DiskBytes, add.DiskBytes)
	check("gpus", int64(limits.GPUs), int64(usage.GPUs), int64(add.GPUs))
	check("concurrency", int64(limits.Concurrency), int64(usage.Concurrency), 1)
	return out
}

func (m *quotaManager) checkLocked(pipeline, project string, add quotaRequest) ([]client.QuotaDiagnostic, string) {
	owner := defaultWorkspaceOwner()
	return m.checkLockedFor(pipeline, project, add, owner, nil)
}

func (m *quotaManager) checkLockedFor(pipeline, project string, add quotaRequest, owner client.WorkspaceOwner, envScope *quotaEnvironmentScope) ([]client.QuotaDiagnostic, string) {
	var diags []client.QuotaDiagnostic
	fallback := m.cfg.DefaultAdmission
	if envScope != nil && envScope.Enabled && envScope.DefaultAdmission != "" {
		fallback = envScope.DefaultAdmission
	}
	// Fleet
	if limits, ok := m.effectiveLimitsForLocked("fleet", "", envScope); ok {
		usage := quotaUsageForActiveFiltered(m.active, nil)
		diags = append(diags, quotaDiagnosticsForLimits("fleet", "", limits, usage, add, m.cfg.DefaultAdmission)...)
	}
	// Workspace
	if owner.Workspace != "" {
		if limits, ok := m.effectiveLimitsForLocked("workspace", owner.Workspace, envScope); ok {
			usage := quotaUsageForActiveFiltered(m.active, func(res quotaReservation) bool {
				return res.Workspace == owner.Workspace
			})
			diags = append(diags, quotaDiagnosticsForLimits("workspace", owner.Workspace, limits, usage, add, fallback)...)
		}
	}
	// Environment
	if owner.Workspace != "" && owner.Environment != "" {
		envKey := owner.Workspace + "/" + owner.Environment
		if limits, ok := m.effectiveLimitsForLocked("environment", envKey, envScope); ok {
			usage := quotaUsageForActiveFiltered(m.active, func(res quotaReservation) bool {
				return res.Workspace == owner.Workspace && res.Environment == owner.Environment
			})
			diags = append(diags, quotaDiagnosticsForLimits("environment", envKey, limits, usage, add, fallback)...)
		}
	}
	// Project
	if project != "" {
		if limits, ok := m.effectiveLimitsForLocked("project", project, envScope); ok {
			usage := quotaUsageForActive(m.active, "", project, false)
			diags = append(diags, quotaDiagnosticsForLimits("project", project, limits, usage, add, fallback)...)
		}
	}
	// Pipeline
	if limits, ok := m.effectiveLimitsForLocked("pipeline", pipeline, envScope); ok {
		usage := quotaUsageForActive(m.active, pipeline, "", false)
		diags = append(diags, quotaDiagnosticsForLimits("pipeline", pipeline, limits, usage, add, fallback)...)
	}
	action := ""
	for _, d := range diags {
		if d.Admission == quotaAdmissionRefuse {
			return diags, quotaAdmissionRefuse
		}
		action = quotaAdmissionQueue
	}
	return diags, action
}

// Acquire evaluates quota admission for a job. It returns an idempotent
// release function once admitted; a refusal returns quotaExceededError and
// the structured decision; cancellation while waiting in queue mode returns
// errQuotaWaitCancelled.
func (d *daemon) acquireQuota(pl pipelineRec, rec *jobRec, rj *runningJob) (func(), *client.JobQuotaDecision, error) {
	if rec == nil {
		return func() {}, nil, nil
	}
	m, err := d.quotaManager()
	if err != nil {
		return nil, nil, err
	}
	req := quotaRequestForPipeline(pl)
	envScope := d.quotaEnvironmentScopeForPipeline(pl.Pipeline.Name)
	owner := client.WorkspaceOwner{Workspace: envScope.Workspace, Environment: envScope.Environment}
	decision := &client.JobQuotaDecision{
		SchemaVersion: client.QuotaSchemaVersion, Status: "admitted",
		Workspace: owner.Workspace, Environment: owner.Environment,
	}
	m.mu.Lock()
	if !m.cfg.Enabled {
		m.mu.Unlock()
		decision.Enforced = false
		return func() {}, decision, nil
	}
	decision.Enforced = true
	for {
		diags, action := m.checkLockedFor(pl.Pipeline.Name, pl.Pipeline.Project, req, owner, &envScope)
		if len(diags) == 0 {
			delete(m.waiters, rec.ID)
			res := quotaReservation{
				JobID: rec.ID, Pipeline: pl.Pipeline.Name, Project: pl.Pipeline.Project,
				Workspace: owner.Workspace, Environment: owner.Environment,
				CPUMillis: req.CPUMillis, MemoryBytes: req.MemoryBytes, DiskBytes: req.DiskBytes,
				GPUs: req.GPUs, StartedAt: m.clock().UTC().Format(time.RFC3339Nano),
			}
			m.active[rec.ID] = res
			if err := m.saveStateLocked(); err != nil {
				delete(m.active, rec.ID)
				m.mu.Unlock()
				return nil, nil, fmt.Errorf("quota accounting persist: %w", err)
			}
			m.broadcastLocked()
			m.mu.Unlock()
			var once sync.Once
			release := func() {
				once.Do(func() {
					m.mu.Lock()
					if _, ok := m.active[rec.ID]; ok {
						delete(m.active, rec.ID)
						_ = m.saveStateLocked()
						m.broadcastLocked()
					}
					m.mu.Unlock()
				})
			}
			decision.Status = "admitted"
			return release, decision, nil
		}
		if action == quotaAdmissionRefuse {
			delete(m.waiters, rec.ID)
			m.mu.Unlock()
			decision.Status = "refused"
			decision.Diagnostics = diags
			decision.Reason = quotaDecisionReason(diags)
			_, _ = d.emitNotificationEvent(client.NotificationEvent{
				ID: "quota:" + rec.ID, Type: "quota.refused", Pipeline: pl.Pipeline.Name, JobID: rec.ID,
				State: "refused", Reason: decision.Reason,
				Fields: map[string]string{"project": pl.Pipeline.Project, "workspace": owner.Workspace, "environment": owner.Environment},
			})
			return nil, decision, &quotaExceededError{Decision: decision}
		}
		// Queue mode: wait for capacity release/config change or cancellation.
		waitCh := m.waitCh
		reason := quotaDecisionReason(diags)
		m.waiters[rec.ID] = quotaWaiter{
			JobID: rec.ID, Pipeline: pl.Pipeline.Name, Project: pl.Pipeline.Project,
			Workspace: owner.Workspace, Environment: owner.Environment, Reason: reason,
		}
		decision.Status = "queued"
		decision.Diagnostics = diags
		decision.Reason = reason
		m.mu.Unlock()
		select {
		case <-waitCh:
		case <-rj.cancelCh:
			m.mu.Lock()
			delete(m.waiters, rec.ID)
			m.mu.Unlock()
			return nil, decision, errQuotaWaitCancelled
		}
		m.mu.Lock()
		delete(m.waiters, rec.ID)
	}
}

func quotaDecisionReason(diags []client.QuotaDiagnostic) string {
	if len(diags) == 0 {
		return ""
	}
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		scope := d.Scope
		if d.Name != "" {
			scope += "/" + d.Name
		}
		parts = append(parts, fmt.Sprintf("%s %s limit %d > %d", scope, d.Dimension, d.Limit, d.Usage+d.Requested))
	}
	return strings.Join(parts, "; ")
}

// SetQuotaConfig validates, persists, and applies a new config, waking any
// queue-mode waiters so they re-evaluate.
func (d *daemon) setQuotaConfig(cfg client.QuotaConfig) (client.QuotaStatus, error) {
	if err := validateQuotaConfig(&cfg); err != nil {
		return client.QuotaStatus{}, err
	}
	m, err := d.quotaManager()
	if err != nil {
		return client.QuotaStatus{}, err
	}
	m.mu.Lock()
	oldCfg := m.cfg
	m.cfg = cfg
	if err := m.saveConfigLocked(); err != nil {
		m.cfg = oldCfg
		m.mu.Unlock()
		return client.QuotaStatus{}, err
	}
	m.broadcastLocked()
	m.mu.Unlock()
	return d.quotaStatus()
}

func (d *daemon) quotaStatus() (client.QuotaStatus, error) {
	m, err := d.quotaManager()
	if err != nil {
		return client.QuotaStatus{}, err
	}
	wsSnapshot, _ := d.workspaceSnapshot()
	now := m.clock().UTC().Format(time.RFC3339Nano)
	m.mu.Lock()
	defer m.mu.Unlock()
	st := client.QuotaStatus{
		SchemaVersion:     client.QuotaSchemaVersion,
		GeneratedAt:       now,
		Enabled:           m.cfg.Enabled,
		DefaultAdmission:  m.cfg.DefaultAdmission,
		Config:            cloneQuotaConfig(m.cfg),
		ProjectUsage:      map[string]client.QuotaUsage{},
		PipelineUsage:     map[string]client.QuotaUsage{},
		WorkspaceUsage:    map[string]client.QuotaUsage{},
		EnvironmentUsage:  map[string]client.QuotaUsage{},
		WorkspaceLimits:   map[string]client.QuotaLimits{},
		EnvironmentLimits: map[string]client.QuotaLimits{},
		ActiveJobs:        []client.QuotaActiveJob{},
		WaitingJobs:       []client.QuotaWaitingJob{},
		Diagnostics:       []client.QuotaDiagnostic{},
	}
	for _, res := range m.active {
		quotaUsageAdd(&st.FleetUsage, res.CPUMillis, res.MemoryBytes, res.DiskBytes, res.GPUs)
		pu := st.PipelineUsage[res.Pipeline]
		quotaUsageAdd(&pu, res.CPUMillis, res.MemoryBytes, res.DiskBytes, res.GPUs)
		st.PipelineUsage[res.Pipeline] = pu
		if res.Project != "" {
			qu := st.ProjectUsage[res.Project]
			quotaUsageAdd(&qu, res.CPUMillis, res.MemoryBytes, res.DiskBytes, res.GPUs)
			st.ProjectUsage[res.Project] = qu
		}
		if res.Workspace != "" {
			wu := st.WorkspaceUsage[res.Workspace]
			quotaUsageAdd(&wu, res.CPUMillis, res.MemoryBytes, res.DiskBytes, res.GPUs)
			st.WorkspaceUsage[res.Workspace] = wu
			if res.Environment != "" {
				key := res.Workspace + "/" + res.Environment
				eu := st.EnvironmentUsage[key]
				quotaUsageAdd(&eu, res.CPUMillis, res.MemoryBytes, res.DiskBytes, res.GPUs)
				st.EnvironmentUsage[key] = eu
			}
		}
		st.ActiveJobs = append(st.ActiveJobs, client.QuotaActiveJob{
			JobID: res.JobID, Pipeline: res.Pipeline, Project: res.Project,
			Workspace: res.Workspace, Environment: res.Environment,
			CPUMillis: res.CPUMillis, MemoryBytes: res.MemoryBytes, DiskBytes: res.DiskBytes,
			GPUs: res.GPUs, StartedAt: res.StartedAt,
		})
	}
	sort.Slice(st.ActiveJobs, func(i, j int) bool {
		if st.ActiveJobs[i].StartedAt != st.ActiveJobs[j].StartedAt {
			return st.ActiveJobs[i].StartedAt < st.ActiveJobs[j].StartedAt
		}
		return st.ActiveJobs[i].JobID < st.ActiveJobs[j].JobID
	})
	for _, w := range m.waiters {
		st.WaitingJobs = append(st.WaitingJobs, client.QuotaWaitingJob{
			JobID: w.JobID, Pipeline: w.Pipeline, Project: w.Project,
			Workspace: w.Workspace, Environment: w.Environment, Reason: w.Reason,
		})
	}
	sort.Slice(st.WaitingJobs, func(i, j int) bool { return st.WaitingJobs[i].JobID < st.WaitingJobs[j].JobID })
	for name := range m.cfg.Workspaces {
		if limits, ok := m.effectiveLimitsForLocked("workspace", name, nil); ok {
			st.WorkspaceLimits[name] = limits
		}
	}
	for name := range m.cfg.Environments {
		if limits, ok := m.effectiveLimitsForLocked("environment", name, nil); ok {
			st.EnvironmentLimits[name] = limits
		}
	}
	if wsSnapshot != nil {
		for _, wsName := range wsSnapshot.names() {
			rec, ok := wsSnapshot.record(wsName)
			if !ok {
				continue
			}
			envNames := make([]string, 0, len(rec.Definition.Environments))
			for envName := range rec.Definition.Environments {
				envNames = append(envNames, envName)
			}
			sort.Strings(envNames)
			for _, envName := range envNames {
				env := rec.Definition.Environments[envName]
				if env.Quotas == nil || (env.Quotas.Enabled != nil && !*env.Quotas.Enabled) {
					continue
				}
				scope := quotaEnvironmentScope{Workspace: wsName, Environment: envName, Enabled: true}
				if env.Quotas.Limits != nil {
					limits := quotaLimitsFromWorkspace(*env.Quotas.Limits)
					scope.Limits = &limits
				}
				scope.Overrides = quotaOverridesFromWorkspace(env.Quotas.Overrides)
				for i := range scope.Overrides {
					if scope.Overrides[i].Scope == "environment" {
						scope.Overrides[i].Name = wsName + "/" + scope.Overrides[i].Name
					}
				}
				envKey := wsName + "/" + envName
				if limits, ok := m.effectiveLimitsForLocked("environment", envKey, &scope); ok {
					st.EnvironmentLimits[envKey] = limits
				}
				for _, o := range scope.Overrides {
					if o.Scope == "workspace" {
						if limits, ok := m.effectiveLimitsForLocked("workspace", o.Name, &scope); ok {
							st.WorkspaceLimits[o.Name] = limits
						}
					}
				}
			}
		}
	}
	if len(st.WorkspaceLimits) == 0 {
		st.WorkspaceLimits = nil
	}
	if len(st.EnvironmentLimits) == 0 {
		st.EnvironmentLimits = nil
	}
	if m.cfg.Enabled {
		var diags []client.QuotaDiagnostic
		seen := map[string]bool{}
		appendScope := func(scopeName, name string, limits client.QuotaLimits, usage client.QuotaUsage, fallback string, requireUsage bool) {
			key := scopeName + "\x00" + name
			if seen[key] {
				return
			}
			if requireUsage {
				used := false
				switch scopeName {
				case "project":
					_, used = st.ProjectUsage[name]
				case "pipeline":
					_, used = st.PipelineUsage[name]
				case "workspace":
					_, used = st.WorkspaceUsage[name]
				case "environment":
					_, used = st.EnvironmentUsage[name]
				}
				if !used {
					return
				}
			}
			seen[key] = true
			diags = append(diags, quotaDiagnosticsForLimits(scopeName, name, limits, usage, quotaRequest{}, fallback)...)
		}
		if limits, ok := m.effectiveLimitsLocked("fleet", ""); ok {
			appendScope("fleet", "", limits, quotaUsageForActive(m.active, "", "", true), m.cfg.DefaultAdmission, false)
		}
		for name := range m.cfg.Projects {
			if limits, ok := m.effectiveLimitsForLocked("project", name, nil); ok {
				appendScope("project", name, limits, quotaUsageForActive(m.active, "", name, false), m.cfg.DefaultAdmission, false)
			}
		}
		for name := range m.cfg.Pipelines {
			if limits, ok := m.effectiveLimitsForLocked("pipeline", name, nil); ok {
				appendScope("pipeline", name, limits, quotaUsageForActive(m.active, name, "", false), m.cfg.DefaultAdmission, false)
			}
		}
		for name := range m.cfg.Workspaces {
			if limits, ok := m.effectiveLimitsForLocked("workspace", name, nil); ok {
				usage := quotaUsageForActiveFiltered(m.active, func(res quotaReservation) bool { return res.Workspace == name })
				appendScope("workspace", name, limits, usage, m.cfg.DefaultAdmission, false)
			}
		}
		for name := range m.cfg.Environments {
			if limits, ok := m.effectiveLimitsForLocked("environment", name, nil); ok {
				usage := quotaUsageForActiveFiltered(m.active, func(res quotaReservation) bool {
					return res.Workspace+"/"+res.Environment == name
				})
				appendScope("environment", name, limits, usage, m.cfg.DefaultAdmission, false)
			}
		}
		// Overrides can introduce scopes with no base map entry; report those
		// too when the scope has active usage.
		for _, o := range m.cfg.Overrides {
			limits, exists := m.effectiveLimitsLocked(o.Scope, o.Name)
			if !exists {
				continue
			}
			var usage client.QuotaUsage
			switch o.Scope {
			case "fleet":
				usage = st.FleetUsage
			case "project":
				usage = st.ProjectUsage[o.Name]
			case "pipeline":
				usage = st.PipelineUsage[o.Name]
			case "workspace":
				usage = st.WorkspaceUsage[o.Name]
			case "environment":
				usage = st.EnvironmentUsage[o.Name]
			}
			appendScope(o.Scope, o.Name, limits, usage, m.cfg.DefaultAdmission, true)
		}
		// Environment declarations contribute effective scopes even when the
		// daemon config has no explicit map entry.
		if wsSnapshot != nil {
			for _, wsName := range wsSnapshot.names() {
				rec, ok := wsSnapshot.record(wsName)
				if !ok {
					continue
				}
				envNames := make([]string, 0, len(rec.Definition.Environments))
				for envName := range rec.Definition.Environments {
					envNames = append(envNames, envName)
				}
				sort.Strings(envNames)
				for _, envName := range envNames {
					env := rec.Definition.Environments[envName]
					if env.Quotas == nil || (env.Quotas.Enabled != nil && !*env.Quotas.Enabled) {
						continue
					}
					scope := quotaEnvironmentScope{
						Workspace: wsName, Environment: envName, Enabled: true,
						DefaultAdmission: env.Quotas.DefaultAdmission,
					}
					if env.Quotas.Limits != nil {
						limits := quotaLimitsFromWorkspace(*env.Quotas.Limits)
						scope.Limits = &limits
					}
					scope.Overrides = quotaOverridesFromWorkspace(env.Quotas.Overrides)
					for i := range scope.Overrides {
						if scope.Overrides[i].Scope == "environment" {
							scope.Overrides[i].Name = wsName + "/" + scope.Overrides[i].Name
						}
					}
					fallback := scope.DefaultAdmission
					if fallback == "" {
						fallback = m.cfg.DefaultAdmission
					}
					envKey := wsName + "/" + envName
					checkScope := func(scopeName, name string, usage client.QuotaUsage, requireUsage bool) {
						if seen[scopeName+"\x00"+name] {
							return
						}
						if limits, exists := m.effectiveLimitsForLocked(scopeName, name, &scope); exists {
							if requireUsage {
								used := false
								switch scopeName {
								case "project":
									_, used = st.ProjectUsage[name]
								case "pipeline":
									_, used = st.PipelineUsage[name]
								case "workspace":
									_, used = st.WorkspaceUsage[name]
								case "environment":
									_, used = st.EnvironmentUsage[name]
								}
								if !used {
									return
								}
							}
							seen[scopeName+"\x00"+name] = true
							diags = append(diags, quotaDiagnosticsForLimits(scopeName, name, limits, usage, quotaRequest{}, fallback)...)
						}
					}
					checkScope("environment", envKey, st.EnvironmentUsage[envKey], false)
					checkScope("workspace", wsName, st.WorkspaceUsage[wsName], false)
					for _, o := range scope.Overrides {
						switch o.Scope {
						case "environment":
							checkScope("environment", o.Name, st.EnvironmentUsage[o.Name], true)
						case "workspace":
							checkScope("workspace", o.Name, st.WorkspaceUsage[o.Name], true)
						case "project":
							checkScope("project", o.Name, st.ProjectUsage[o.Name], true)
						case "pipeline":
							checkScope("pipeline", o.Name, st.PipelineUsage[o.Name], true)
						}
					}
				}
			}
		}
		st.Diagnostics = diags
		if st.Diagnostics == nil {
			st.Diagnostics = []client.QuotaDiagnostic{}
		}
	}
	return st, nil
}

func cloneQuotaConfig(in client.QuotaConfig) client.QuotaConfig {
	out := in
	if in.Projects != nil {
		out.Projects = make(map[string]client.QuotaLimits, len(in.Projects))
		for k, v := range in.Projects {
			out.Projects[k] = v
		}
	}
	if in.Pipelines != nil {
		out.Pipelines = make(map[string]client.QuotaLimits, len(in.Pipelines))
		for k, v := range in.Pipelines {
			out.Pipelines[k] = v
		}
	}
	if in.Workspaces != nil {
		out.Workspaces = make(map[string]client.QuotaLimits, len(in.Workspaces))
		for k, v := range in.Workspaces {
			out.Workspaces[k] = v
		}
	}
	if in.Environments != nil {
		out.Environments = make(map[string]client.QuotaLimits, len(in.Environments))
		for k, v := range in.Environments {
			out.Environments[k] = v
		}
	}
	out.Overrides = append([]client.QuotaOverride(nil), in.Overrides...)
	return out
}

// daemonJobQuota adapts the quota manager to the orchestrator admission seam.
type daemonJobQuota struct{ d *daemon }

func (q daemonJobQuota) Acquire(pl pipelineRec, rec *jobRec, rj *runningJob) (func(), *client.JobQuotaDecision, error) {
	return q.d.acquireQuota(pl, rec, rj)
}
