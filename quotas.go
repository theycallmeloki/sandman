package main

import (
	"encoding/json"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"

	"sandman/client"
	"sandman/internal/quota"
	"sandman/internal/stateinventory"
)

var errQuotaWaitCancelled = quota.ErrWaitCancelled

func (d *daemon) quotaManager() (*quota.Manager, error) {
	rt := d.runtime()
	rt.quotaInitMu.Lock()
	defer rt.quotaInitMu.Unlock()
	if rt.quotaMgr != nil {
		return rt.quotaMgr, nil
	}

	m, err := quota.Open(filepath.Join(d.state, stateinventory.RootQuotas), func(res *client.QuotaActiveJob) bool {
		if !d.quotaReservationJobActive(res.JobID) {
			return false
		}
		if res.Workspace == "" {
			if owner, _, err := d.resolvePipelineOwner(res.Pipeline); err == nil && owner.Workspace != "" {
				res.Workspace = owner.Workspace
				res.Environment = owner.Environment
			}
		}
		return true
	})
	if err != nil {
		return nil, err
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

func quotaRequestForPipeline(pl pipelineRec) quota.Request {
	var req quota.Request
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
			req.GPUs = max(rr.GPU, 0) * par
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

func (d *daemon) acquireQuota(pl pipelineRec, rec *jobRec, rj *runningJob) (func(), *client.JobQuotaDecision, error) {
	if rec == nil {
		return func() {}, nil, nil
	}
	m, err := d.quotaManager()
	if err != nil {
		return nil, nil, err
	}
	req := quotaRequestForPipeline(pl)

	owner, env, ok, err := d.workspaceEnvironmentForPipeline(pl.Pipeline.Name)
	if err != nil || !ok {
		env.Quotas = nil
	}
	req.JobID = rec.ID
	req.Pipeline = pl.Pipeline.Name
	req.Project = pl.Pipeline.Project
	req.Scope = quota.ResolveEnvironment(owner.Workspace, owner.Environment, env.Quotas)
	var cancel <-chan struct{}
	if rj != nil {
		cancel = rj.cancelCh
	}
	release, decision, err := m.Acquire(req, cancel)
	if decision != nil && decision.Status == "refused" {
		_, _ = d.emitNotificationEvent(client.NotificationEvent{
			ID: "quota:" + rec.ID, Type: "quota.refused", Pipeline: pl.Pipeline.Name, JobID: rec.ID,
			State: "refused", Reason: decision.Reason,
			Fields: map[string]string{"project": pl.Pipeline.Project, "workspace": owner.Workspace, "environment": owner.Environment},
		})
	}
	return release, decision, err
}

func (d *daemon) setQuotaConfig(cfg client.QuotaConfig) (client.QuotaStatus, error) {
	m, err := d.quotaManager()
	if err != nil {
		return client.QuotaStatus{}, err
	}

	if err := m.SetConfig(cfg); err != nil {
		return client.QuotaStatus{}, err
	}
	return d.quotaStatus()
}

func (d *daemon) quotaStatus() (client.QuotaStatus, error) {
	m, err := d.quotaManager()
	if err != nil {
		return client.QuotaStatus{}, err
	}
	wsSnapshot, _ := d.workspaceSnapshot()

	var scopes []quota.Environment
	if wsSnapshot != nil {
		for _, wsName := range wsSnapshot.names() {
			rec, ok := wsSnapshot.record(wsName)
			if !ok {
				continue
			}

			for _, name := range slices.Sorted(maps.Keys(rec.Definition.Environments)) {
				env := rec.Definition.Environments[name]
				if env.Quotas != nil {
					scopes = append(scopes, quota.ResolveEnvironment(wsName, name, env.Quotas))
				}
			}
		}
	}
	return m.Status(scopes), nil
}

// daemonJobQuota adapts the quota manager to the orchestrator admission seam.
type daemonJobQuota struct{ d *daemon }

func (q daemonJobQuota) Acquire(pl pipelineRec, rec *jobRec, rj *runningJob) (func(), *client.JobQuotaDecision, error) {
	return q.d.acquireQuota(pl, rec, rj)
}
