package quota

import (
	"maps"
	"slices"
	"sort"
	"time"

	"sandman/client"
)

// Status returns accounting for the current reservations and the supplied
// workspace scopes. Callers pass scopes in workspace and environment order.
func (m *Manager) Status(scopes []Environment) client.QuotaStatus {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	m.mu.Lock()
	defer m.mu.Unlock()
	st := client.QuotaStatus{
		SchemaVersion:     client.QuotaSchemaVersion,
		GeneratedAt:       now,
		Enabled:           m.cfg.Enabled,
		DefaultAdmission:  m.cfg.DefaultAdmission,
		Config:            cloneConfig(m.cfg),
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
		addUsage(&st.FleetUsage, res)
		pu := st.PipelineUsage[res.Pipeline]
		addUsage(&pu, res)
		st.PipelineUsage[res.Pipeline] = pu
		if res.Project != "" {
			qu := st.ProjectUsage[res.Project]
			addUsage(&qu, res)
			st.ProjectUsage[res.Project] = qu
		}
		if res.Workspace != "" {
			wu := st.WorkspaceUsage[res.Workspace]
			addUsage(&wu, res)
			st.WorkspaceUsage[res.Workspace] = wu
			if res.Environment != "" {
				key := res.Workspace + "/" + res.Environment
				eu := st.EnvironmentUsage[key]
				addUsage(&eu, res)
				st.EnvironmentUsage[key] = eu
			}
		}

		st.ActiveJobs = append(st.ActiveJobs, res)
	}
	sort.Slice(st.ActiveJobs, func(i, j int) bool {
		if st.ActiveJobs[i].StartedAt != st.ActiveJobs[j].StartedAt {
			return st.ActiveJobs[i].StartedAt < st.ActiveJobs[j].StartedAt
		}
		return st.ActiveJobs[i].JobID < st.ActiveJobs[j].JobID
	})
	for _, w := range m.waiters {
		st.WaitingJobs = append(st.WaitingJobs, w)
	}
	sort.Slice(st.WaitingJobs, func(i, j int) bool { return st.WaitingJobs[i].JobID < st.WaitingJobs[j].JobID })
	for name := range m.cfg.Workspaces {
		if limits, ok := m.effectiveLimitsLocked("workspace", name, nil); ok {
			st.WorkspaceLimits[name] = limits
		}
	}
	for name := range m.cfg.Environments {
		if limits, ok := m.effectiveLimitsLocked("environment", name, nil); ok {
			st.EnvironmentLimits[name] = limits
		}
	}

	for _, scope := range scopes {
		if !scope.Enabled {
			continue
		}
		envKey := scope.Workspace + "/" + scope.Environment
		if limits, ok := m.effectiveLimitsLocked("environment", envKey, &scope); ok {
			st.EnvironmentLimits[envKey] = limits
		}
		for _, o := range scope.Overrides {
			if o.Scope == "workspace" {
				if limits, ok := m.effectiveLimitsLocked("workspace", o.Name, &scope); ok {
					st.WorkspaceLimits[o.Name] = limits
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
		m.addDiagnosticsLocked(&st, scopes)
	}
	return st
}

func (m *Manager) addDiagnosticsLocked(st *client.QuotaStatus, scopes []Environment) {
	type scopeKey struct{ kind, name string }
	seen := map[scopeKey]bool{}
	check := func(kind, name string, env *Environment, requireUsage bool) {
		key := scopeKey{kind, name}
		if seen[key] {
			return
		}
		var usage client.QuotaUsage
		var used bool
		switch kind {
		case "fleet":
			usage, used = st.FleetUsage, true
		case "workspace":
			usage, used = st.WorkspaceUsage[name]
		case "environment":
			usage, used = st.EnvironmentUsage[name]
		case "pipeline":
			usage, used = st.PipelineUsage[name]
		case "project":
			usage, used = st.ProjectUsage[name]
		}
		if requireUsage && !used {
			return
		}
		limits, ok := m.effectiveLimitsLocked(kind, name, env)
		if !ok {
			return
		}
		seen[key] = true
		fallback := m.cfg.DefaultAdmission
		if env != nil && env.DefaultAdmission != "" {
			fallback = env.DefaultAdmission
		}
		st.Diagnostics = append(st.Diagnostics, diagnosticsForLimits(kind, name, limits, usage, Request{}, fallback)...)
	}
	check("fleet", "", nil, false)
	for _, base := range []struct {
		kind   string
		limits map[string]client.QuotaLimits
	}{
		{"project", m.cfg.Projects},
		{"pipeline", m.cfg.Pipelines},
		{"workspace", m.cfg.Workspaces},
		{"environment", m.cfg.Environments},
	} {
		for _, name := range slices.Sorted(maps.Keys(base.limits)) {
			check(base.kind, name, nil, false)
		}
	}
	for _, o := range m.cfg.Overrides {
		check(o.Scope, o.Name, nil, true)
	}
	for _, scope := range scopes {
		if !scope.Enabled {
			continue
		}
		check("environment", scope.Workspace+"/"+scope.Environment, &scope, false)
		check("workspace", scope.Workspace, &scope, false)
		for _, o := range scope.Overrides {
			if o.Scope != "fleet" {
				check(o.Scope, o.Name, &scope, true)
			}
		}
	}
}
