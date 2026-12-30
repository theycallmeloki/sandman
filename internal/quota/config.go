package quota

import (
	"fmt"
	"maps"
	"strings"

	"sandman/client"
)

const (
	Refuse = "refuse"
	Queue  = "queue"
)

// Environment carries the workspace/environment quota declaration
// resolved for one pipeline admission or status evaluation.
type Environment struct {
	Workspace        string
	Environment      string
	Enabled          bool
	DefaultAdmission string
	Limits           *client.QuotaLimits
	Overrides        []client.QuotaOverride
}

// ResolveEnvironment binds workspace-local overrides to the owning workspace.
func ResolveEnvironment(workspace, environment string, q *client.WorkspaceQuotas) Environment {
	scope := Environment{Workspace: workspace, Environment: environment}
	if q == nil || (q.Enabled != nil && !*q.Enabled) {
		return scope
	}
	scope.Enabled = true
	scope.DefaultAdmission = q.DefaultAdmission
	if q.Limits != nil {
		limits := limitsFromWorkspace(*q.Limits)
		scope.Limits = &limits
	}
	scope.Overrides = overridesFromWorkspace(q.Overrides)
	for i := range scope.Overrides {
		if scope.Overrides[i].Scope == "environment" && scope.Workspace != "" {
			scope.Overrides[i].Name = scope.Workspace + "/" + scope.Overrides[i].Name
		}
	}
	return scope
}

func limitsFromWorkspace(l client.WorkspaceQuotaLimits) client.QuotaLimits {
	return client.QuotaLimits{
		CPUMillis: l.CPUMillis, MemoryBytes: l.MemoryBytes, DiskBytes: l.DiskBytes,
		Concurrency: l.Concurrency, GPUs: l.GPUs, Admission: l.Admission,
	}
}

func overridesFromWorkspace(overrides []client.WorkspaceQuotaOverride) []client.QuotaOverride {
	out := make([]client.QuotaOverride, 0, len(overrides))
	for _, o := range overrides {
		out = append(out, client.QuotaOverride{
			Scope: o.Scope, Name: o.Name, Priority: o.Priority,
			Limits: limitsFromWorkspace(o.Limits), Reason: o.Reason,
		})
	}
	return out
}

func (m *Manager) effectiveLimitsLocked(scope, name string, envScope *Environment) (client.QuotaLimits, bool) {
	var limits client.QuotaLimits
	exists := false
	switch scope {
	case "fleet":
		limits, exists = m.cfg.Fleet, true
	case "workspace":
		limits, exists = m.cfg.Workspaces[name]
	case "environment":
		limits, exists = m.cfg.Environments[name]
		if envScope != nil && envScope.Enabled && envScope.Limits != nil &&
			envScope.Workspace+"/"+envScope.Environment == name {
			limits, exists = *envScope.Limits, true
		}
	case "project":
		limits, exists = m.cfg.Projects[name]
	case "pipeline":
		limits, exists = m.cfg.Pipelines[name]
	}

	// Matching overrides always share the same scope. At equal priority a
	// workspace declaration wins over a daemon override. Otherwise the first
	// entry at a priority wins within its source.
	bestPriority := -1
	bestEnv := false
	consider := func(o client.QuotaOverride, fromEnv bool) {
		if o.Scope != scope {
			return
		}
		if scope != "fleet" && o.Name != name {
			return
		}

		if o.Priority > bestPriority || (o.Priority == bestPriority && fromEnv && !bestEnv) {
			limits, exists = o.Limits, true
			bestPriority, bestEnv = o.Priority, fromEnv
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

func cloneConfig(cfg client.QuotaConfig) client.QuotaConfig {
	cfg.Projects = maps.Clone(cfg.Projects)
	cfg.Pipelines = maps.Clone(cfg.Pipelines)
	cfg.Workspaces = maps.Clone(cfg.Workspaces)
	cfg.Environments = maps.Clone(cfg.Environments)
	cfg.Overrides = append([]client.QuotaOverride(nil), cfg.Overrides...)
	return cfg
}

func validateLimits(name string, l client.QuotaLimits) error {
	if l.CPUMillis < 0 || l.MemoryBytes < 0 || l.DiskBytes < 0 || l.Concurrency < 0 || l.GPUs < 0 {
		return fmt.Errorf("%s: quota limits must be non-negative", name)
	}
	switch l.Admission {
	case "", Refuse, Queue:
	default:
		return fmt.Errorf("%s.admission: must be %q or %q", name, Refuse, Queue)
	}
	return nil
}

func validateScopeName(kind, name string) error {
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

func validateEnvironmentName(name string) error {
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return fmt.Errorf("environment name %q must be workspace/environment", name)
	}
	if err := validateScopeName("workspace", parts[0]); err != nil {
		return err
	}
	return validateScopeName("environment", parts[1])
}

func validateConfig(cfg *client.QuotaConfig) error {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.QuotaSchemaVersion
	}
	if cfg.SchemaVersion != client.QuotaSchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", cfg.SchemaVersion, client.QuotaSchemaVersion)
	}
	if cfg.DefaultAdmission == "" {
		cfg.DefaultAdmission = Refuse
	}
	switch cfg.DefaultAdmission {
	case Refuse, Queue:
	default:
		return fmt.Errorf("defaultAdmission: must be %q or %q", Refuse, Queue)
	}
	if err := validateLimits("fleet", cfg.Fleet); err != nil {
		return err
	}
	for name, l := range cfg.Projects {
		if err := validateScopeName("project", name); err != nil {
			return err
		}
		if err := validateLimits("projects."+name, l); err != nil {
			return err
		}
	}
	for name, l := range cfg.Pipelines {
		if err := validateScopeName("pipeline", name); err != nil {
			return err
		}
		if err := validateLimits("pipelines."+name, l); err != nil {
			return err
		}
	}
	for name, l := range cfg.Workspaces {
		if err := validateScopeName("workspace", name); err != nil {
			return err
		}
		if err := validateLimits("workspaces."+name, l); err != nil {
			return err
		}
	}
	for name, l := range cfg.Environments {
		if err := validateEnvironmentName(name); err != nil {
			return err
		}
		if err := validateLimits("environments."+name, l); err != nil {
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
			if err := validateScopeName(o.Scope, o.Name); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		case "environment":
			if err := validateEnvironmentName(o.Name); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		default:
			return fmt.Errorf("%s.scope: must be fleet, workspace, environment, project, or pipeline", label)
		}
		if o.Priority < 0 {
			return fmt.Errorf("%s.priority: must be non-negative", label)
		}
		if err := validateLimits(label+".limits", o.Limits); err != nil {
			return err
		}
	}
	return nil
}
