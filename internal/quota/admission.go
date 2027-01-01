package quota

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/resources"
)

var ErrWaitCancelled = errors.New("quota queue wait cancelled")

// ExceededError carries the structured refusal decision; the job
// record persists Decision, and the error string names the limiting scope
// and dimension for humans.
type ExceededError struct {
	Decision *client.JobQuotaDecision
}

func (e *ExceededError) Error() string {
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

// Request describes one job and the resources it reserves while active.
type Request struct {
	JobID       string
	Pipeline    string
	Project     string
	Scope       Environment
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
	GPUs        int
}

// PipelineRequest reserves GPUs across all configured parallel workers.
// CPU and memory are charged once, using limits when requests are absent.
func PipelineRequest(p client.Pipeline) Request {
	amounts := resources.Requested(p.Transform)
	if p.Transform != nil {
		amounts = amounts.WithLimits(p.Transform.ResourceLimits)
	}
	parallelism := 1
	if p.Parallelism != nil {
		parallelism = max(1, p.Parallelism.Constant)
	}
	return Request{
		Pipeline: p.Name, Project: p.Project,
		CPUMillis: amounts.CPUMillis, MemoryBytes: amounts.MemoryBytes,
		DiskBytes: amounts.DiskBytes, GPUs: amounts.GPUsPerDatum * parallelism,
	}
}

func addUsage(u *client.QuotaUsage, res client.QuotaActiveJob) {
	u.CPUMillis += res.CPUMillis
	u.MemoryBytes += res.MemoryBytes
	u.DiskBytes += res.DiskBytes
	u.Concurrency++
	u.GPUs += res.GPUs
}

func admissionForLimits(l client.QuotaLimits, fallback string) string {
	if l.Admission != "" {
		return l.Admission
	}
	if fallback == "" {
		return Refuse
	}
	return fallback
}

func diagnosticsForLimits(scope, name string, limits client.QuotaLimits, usage client.QuotaUsage, add Request, fallbackAdmission string) []client.QuotaDiagnostic {
	admission := admissionForLimits(limits, fallbackAdmission)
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

// Check scopes in diagnostic order, aggregating active jobs in a single pass.
func (m *Manager) checkLocked(req Request) ([]client.QuotaDiagnostic, string) {
	scope := &req.Scope
	var fleet, workspace, environment, project, pipeline client.QuotaUsage
	for _, res := range m.active {
		addUsage(&fleet, res)
		if res.Workspace == scope.Workspace {
			addUsage(&workspace, res)
			if res.Environment == scope.Environment {
				addUsage(&environment, res)
			}
		}
		if res.Project == req.Project {
			addUsage(&project, res)
		}
		if res.Pipeline == req.Pipeline {
			addUsage(&pipeline, res)
		}
	}
	var diags []client.QuotaDiagnostic
	check := func(kind, name string, usage client.QuotaUsage) {
		limits, ok := m.effectiveLimitsLocked(kind, name, scope)
		if !ok {
			return
		}
		fallback := m.cfg.DefaultAdmission
		if kind != "fleet" && scope.Enabled && scope.DefaultAdmission != "" {
			fallback = scope.DefaultAdmission
		}
		diags = append(diags, diagnosticsForLimits(kind, name, limits, usage, req, fallback)...)
	}
	check("fleet", "", fleet)
	if scope.Workspace != "" {
		check("workspace", scope.Workspace, workspace)
		if scope.Environment != "" {
			check("environment", scope.Workspace+"/"+scope.Environment, environment)
		}
	}
	if req.Project != "" {
		check("project", req.Project, project)
	}
	check("pipeline", req.Pipeline, pipeline)
	action := ""
	for _, d := range diags {
		if d.Admission == Refuse {
			return diags, Refuse
		}
		action = Queue
	}
	return diags, action
}

// Acquire durably reserves capacity and returns an idempotent release function.
// A refusal includes its structured decision. Cancellation while queued
// returns ErrWaitCancelled.
func (m *Manager) Acquire(req Request, cancel <-chan struct{}) (func(), *client.JobQuotaDecision, error) {
	decision := &client.JobQuotaDecision{
		SchemaVersion: client.QuotaSchemaVersion, Status: "admitted",
		Workspace: req.Scope.Workspace, Environment: req.Scope.Environment,
	}
	m.mu.Lock()
	if !m.cfg.Enabled {
		m.mu.Unlock()
		decision.Enforced = false
		return func() {}, decision, nil
	}
	decision.Enforced = true
	for {
		diags, action := m.checkLocked(req)
		if len(diags) == 0 {
			delete(m.waiters, req.JobID)
			res := client.QuotaActiveJob{
				JobID: req.JobID, Pipeline: req.Pipeline, Project: req.Project,
				Workspace: req.Scope.Workspace, Environment: req.Scope.Environment,
				CPUMillis: req.CPUMillis, MemoryBytes: req.MemoryBytes, DiskBytes: req.DiskBytes,
				GPUs: req.GPUs, StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
			}
			m.active[req.JobID] = res
			if err := m.saveStateLocked(); err != nil {
				delete(m.active, req.JobID)
				m.mu.Unlock()
				return nil, nil, fmt.Errorf("quota accounting persist: %w", err)
			}
			m.broadcastLocked()
			m.mu.Unlock()
			release := sync.OnceFunc(func() {
				m.mu.Lock()
				if _, ok := m.active[req.JobID]; ok {
					delete(m.active, req.JobID)
					_ = m.saveStateLocked()
					m.broadcastLocked()
				}
				m.mu.Unlock()
			})
			decision.Status = "admitted"
			return release, decision, nil
		}
		if action == Refuse {
			delete(m.waiters, req.JobID)
			m.mu.Unlock()
			decision.Status = "refused"
			decision.Diagnostics = diags
			decision.Reason = decisionReason(diags)
			return nil, decision, &ExceededError{Decision: decision}
		}
		// Queue mode: wait for capacity release/config change or cancellation.
		waitCh := m.waitCh
		reason := decisionReason(diags)
		m.waiters[req.JobID] = client.QuotaWaitingJob{
			JobID: req.JobID, Pipeline: req.Pipeline, Project: req.Project,
			Workspace: req.Scope.Workspace, Environment: req.Scope.Environment, Reason: reason,
		}
		decision.Status = "queued"
		decision.Diagnostics = diags
		decision.Reason = reason
		m.mu.Unlock()
		select {
		case <-waitCh:
		case <-cancel:
			m.mu.Lock()
			delete(m.waiters, req.JobID)
			m.mu.Unlock()
			return nil, decision, ErrWaitCancelled
		}
		m.mu.Lock()
		delete(m.waiters, req.JobID)
	}
}

func decisionReason(diags []client.QuotaDiagnostic) string {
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
