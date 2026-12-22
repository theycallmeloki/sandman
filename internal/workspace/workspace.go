// Package workspace validates workspace/environment definitions (ADR 0013)
// and provides their deterministic canonical representation. Validation is
// purely offline and strict: unknown fields are rejected, names/branches/
// durations/limits are range checked, resource ownership is exclusive within
// a workspace, and secret-like config variables are refused.
package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"sandman/client"
	"sandman/internal/approvals"
)

const (
	// DirName is the daemon state root holding workspace state.
	DirName = "workspaces"
	// OwnershipFileName is the exclusive ownership index under DirName.
	OwnershipFileName = "ownership.json"
	// AccessFileName holds scoped role bindings under DirName (no credentials).
	AccessFileName = "access.json"
	// MaxDefinitionBytes bounds workspace definition documents.
	MaxDefinitionBytes = 4 << 20
)

// Record is the persisted form of one workspace definition.
type Record struct {
	SchemaVersion int              `json:"schemaVersion"`
	Version       int              `json:"version"`
	ContentHash   string           `json:"contentHash"`
	CreatedAt     string           `json:"createdAt,omitempty"`
	UpdatedAt     string           `json:"updatedAt,omitempty"`
	Definition    client.Workspace `json:"definition"`
}

// ValidationError aggregates one or more strict validation problems.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	if e == nil || len(e.Problems) == 0 {
		return "invalid workspace definition"
	}
	return strings.Join(e.Problems, "; ")
}

var (
	safeNameRE       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	labelKeyRE       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._/-]{0,63}$`)
	variableKeyRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	placementLabelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	currencyRE       = regexp.MustCompile(`^[A-Z]{3}$`)
	durationRE       = regexp.MustCompile(`^(0|[0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`)
)

// DefaultDefinition returns the implicit default workspace created by the
// workspaces-v1 migration and resolved for legacy unowned resources.
func DefaultDefinition() client.Workspace {
	return client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               client.DefaultWorkspaceName,
		DefaultEnvironment: client.DefaultEnvironmentName,
		Environments: map[string]client.WorkspaceEnvironment{
			client.DefaultEnvironmentName: {Kind: "custom"},
		},
	}
}

// Normalize returns a deep copy with order-insensitive collections sorted so
// canonical hashing and persisted documents are deterministic.
func Normalize(def client.Workspace) client.Workspace {
	raw, err := json.Marshal(def)
	if err != nil {
		return def
	}
	var out client.Workspace
	if err := json.Unmarshal(raw, &out); err != nil {
		return def
	}
	for name, env := range out.Environments {
		sort.Strings(env.Repos)
		sort.Strings(env.Pipelines)
		sort.Slice(env.Deployments, func(i, j int) bool {
			return env.Deployments[i].Name < env.Deployments[j].Name
		})
		for i := range env.Deployments {
			sort.Strings(env.Deployments[i].Pipelines)
			sort.Strings(env.Deployments[i].Repos)
		}
		if env.Config != nil {
			sort.Strings(env.Config.PlacementLabels)
		}
		if env.Policies != nil && env.Policies.Branches != nil {
			sort.Strings(env.Policies.Branches.ProtectedBranches)
		}
		if env.Policies != nil && env.Policies.Promotion != nil {
			for i := range env.Policies.Promotion.ApprovalStages {
				stage := &env.Policies.Promotion.ApprovalStages[i]
				sort.Strings(stage.Approvers.Permissions)
				sort.Strings(stage.Approvers.Roles)
			}
			for i := range env.Policies.Promotion.RiskGates {
				gate := &env.Policies.Promotion.RiskGates[i]
				sortRiskCriteria(gate.When.Any)
				sortRiskCriteria(gate.When.All)
			}
		}
		if env.Quotas != nil {
			sort.Slice(env.Quotas.Overrides, func(i, j int) bool {
				a, b := env.Quotas.Overrides[i], env.Quotas.Overrides[j]
				if a.Scope != b.Scope {
					return a.Scope < b.Scope
				}
				if a.Name != b.Name {
					return a.Name < b.Name
				}
				return a.Priority < b.Priority
			})
		}
		out.Environments[name] = env
	}
	return out
}

// CanonicalHash returns the sha256 content hash of the normalized definition.
func CanonicalHash(def client.Workspace) string {
	b, err := json.Marshal(Normalize(def))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Parse parses and validates one workspace definition document (YAML or
// JSON, strict fields) and returns its normalized form.
func Parse(data []byte) (client.Workspace, error) {
	if len(data) > MaxDefinitionBytes {
		return client.Workspace{}, fmt.Errorf("workspace definition is %d bytes; the limit is %d bytes", len(data), MaxDefinitionBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return client.Workspace{}, errors.New("workspace definition is empty")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var raw any
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return client.Workspace{}, errors.New("workspace definition is empty")
		}
		return client.Workspace{}, fmt.Errorf("invalid workspace definition: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return client.Workspace{}, errors.New("multiple documents are not supported; provide one workspace definition")
	} else if !errors.Is(err, io.EOF) {
		return client.Workspace{}, fmt.Errorf("invalid workspace definition: %v", err)
	}
	if _, ok := raw.(map[string]any); !ok {
		return client.Workspace{}, errors.New("workspace definition must be a mapping at the top level")
	}
	jsonBytes, err := json.Marshal(raw)
	if err != nil {
		return client.Workspace{}, fmt.Errorf("workspace definition must use string keys and JSON-compatible values: %v", err)
	}
	jdec := json.NewDecoder(bytes.NewReader(jsonBytes))
	jdec.DisallowUnknownFields()
	var def client.Workspace
	if err := jdec.Decode(&def); err != nil {
		return client.Workspace{}, fmt.Errorf("invalid workspace definition: %v", err)
	}
	if err := Validate(def); err != nil {
		return client.Workspace{}, err
	}
	return Normalize(def), nil
}

// ParseFile reads, parses, and validates a workspace definition file.
func ParseFile(path string) (client.Workspace, error) {
	info, err := os.Stat(path)
	if err != nil {
		return client.Workspace{}, fmt.Errorf("read workspace definition: %v", err)
	}
	if info.IsDir() {
		return client.Workspace{}, fmt.Errorf("workspace path %q is a directory; pass a workspace definition file", path)
	}
	if info.Size() > MaxDefinitionBytes {
		return client.Workspace{}, fmt.Errorf("workspace definition is %d bytes; the limit is %d bytes", info.Size(), MaxDefinitionBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return client.Workspace{}, fmt.Errorf("read workspace definition: %v", err)
	}
	return Parse(data)
}

// Validate performs strict semantic validation of a decoded workspace.
func Validate(def client.Workspace) error {
	v := &validator{}
	v.workspace(def)
	if len(v.problems) > 0 {
		return &ValidationError{Problems: v.problems}
	}
	return nil
}

type validator struct {
	problems []string
}

func (v *validator) add(format string, args ...any) {
	v.problems = append(v.problems, fmt.Sprintf(format, args...))
}

func safeName(name string) bool { return safeNameRE.MatchString(name) }

func branchName(name string) bool {
	if name == "" || len(name) > 256 || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	return true
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func looksLikeCredentialKey(key string) bool {
	l := strings.ToLower(key)
	for _, marker := range []string{"password", "passwd", "token", "secret", "credential", "apikey", "api_key", "authorization"} {
		if strings.Contains(l, marker) {
			return true
		}
	}
	return false
}

func looksLikeCredentialValue(value string) bool {
	t := strings.TrimSpace(value)
	for _, marker := range []string{"sk-", "ghp_", "github_pat_", "AKIA", "ASIA", "-----BEGIN ", "Bearer ", "Basic "} {
		if strings.HasPrefix(t, marker) {
			return true
		}
	}
	return false
}

func (v *validator) labels(path string, labels map[string]string) {
	if len(labels) > 64 {
		v.add("%s: at most 64 labels are allowed", path)
	}
	for k, val := range labels {
		if !labelKeyRE.MatchString(k) {
			v.add("%s.%s: invalid label key", path, k)
		}
		if runeLen(val) > 512 {
			v.add("%s.%s: label value exceeds 512 characters", path, k)
		}
	}
}

func (v *validator) duration(path, value string) {
	if value == "" {
		return
	}
	if !durationRE.MatchString(value) {
		v.add("%s: %q is not a non-negative Go duration", path, value)
		return
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		v.add("%s: %q is not a non-negative Go duration", path, value)
	}
}

func (v *validator) workspace(def client.Workspace) {
	if def.APIVersion == "" {
		v.add("apiVersion is required (use %q)", client.WorkspaceAPIVersion)
	} else if def.APIVersion != client.WorkspaceAPIVersion {
		v.add("apiVersion: unsupported value %q (use %q)", def.APIVersion, client.WorkspaceAPIVersion)
	}
	if def.Kind == "" {
		v.add("kind is required (use %q)", client.WorkspaceKind)
	} else if def.Kind != client.WorkspaceKind {
		v.add("kind: unsupported value %q (use %q)", def.Kind, client.WorkspaceKind)
	}
	if !safeName(def.Name) {
		v.add("name: %q is not a safe name", def.Name)
	}
	if runeLen(def.DisplayName) > 256 {
		v.add("displayName exceeds 256 characters")
	}
	if runeLen(def.Description) > 2048 {
		v.add("description exceeds 2048 characters")
	}
	v.labels("labels", def.Labels)
	if len(def.Environments) == 0 {
		v.add("environments: at least one environment is required")
	}
	if len(def.Environments) > 64 {
		v.add("environments: at most 64 environments are allowed")
	}
	if def.DefaultEnvironment != "" {
		if !safeName(def.DefaultEnvironment) {
			v.add("defaultEnvironment: %q is not a safe name", def.DefaultEnvironment)
		} else if _, ok := def.Environments[def.DefaultEnvironment]; !ok {
			v.add("defaultEnvironment: environment %q is not declared", def.DefaultEnvironment)
		}
	}

	envNames := make([]string, 0, len(def.Environments))
	for name := range def.Environments {
		envNames = append(envNames, name)
	}
	sort.Strings(envNames)

	owners := map[string]string{} // kind/name -> environment
	deployments := map[string]string{}
	for _, name := range envNames {
		env := def.Environments[name]
		path := "environments." + name
		if !safeName(name) {
			v.add("environments: %q is not a safe name", name)
		}
		switch env.Kind {
		case "development", "staging", "production", "custom":
		case "":
			v.add("%s.kind: kind is required", path)
		default:
			v.add("%s.kind: unsupported value %q", path, env.Kind)
		}
		if runeLen(env.Description) > 1024 {
			v.add("%s.description exceeds 1024 characters", path)
		}
		v.labels(path+".labels", env.Labels)
		v.uniqueSafeNames(path+".repos", env.Repos, 1000)
		v.uniqueSafeNames(path+".pipelines", env.Pipelines, 1000)
		if len(env.Deployments) > 1000 {
			v.add("%s.deployments: at most 1000 deployments are allowed", path)
		}
		deploymentNames := map[string]bool{}
		for i, dep := range env.Deployments {
			dpath := fmt.Sprintf("%s.deployments[%d]", path, i)
			if !safeName(dep.Name) {
				v.add("%s.name: %q is not a safe name", dpath, dep.Name)
			} else if deploymentNames[dep.Name] {
				v.add("%s.name: duplicate deployment name %q", dpath, dep.Name)
			} else if other, dup := deployments[dep.Name]; dup {
				v.add("%s.name: deployment %q is already declared in environment %q", dpath, dep.Name, other)
			} else {
				deploymentNames[dep.Name] = true
				deployments[dep.Name] = name
			}
			if !safeName(dep.Project) {
				v.add("%s.project: %q is not a safe name", dpath, dep.Project)
			}
			if runeLen(dep.Description) > 512 {
				v.add("%s.description exceeds 512 characters", dpath)
			}
			v.uniqueSafeNames(dpath+".pipelines", dep.Pipelines, 1000)
			v.uniqueSafeNames(dpath+".repos", dep.Repos, 1000)
		}
		v.config(path+".config", env.Config)
		v.policies(path+".policies", env.Policies)
		v.quotas(path+".quotas", env.Quotas)
		v.retention(path+".retention", env.Retention)
		v.attribution(path+".attribution", env.Attribution)
		v.health(path+".health", env.Health)

		claim := func(kind, resource string) {
			key := kind + "\x00" + resource
			if prev, ok := owners[key]; ok && prev != name {
				v.add("%s: %s %q is already owned by environment %q; ownership is exclusive", path, kind, resource, prev)
				return
			}
			owners[key] = name
		}
		for _, repo := range env.Repos {
			claim("repository", repo)
		}
		for _, pipeline := range env.Pipelines {
			claim("pipeline", pipeline)
		}
		for _, dep := range env.Deployments {
			for _, repo := range dep.Repos {
				claim("repository", repo)
			}
			for _, pipeline := range dep.Pipelines {
				claim("pipeline", pipeline)
			}
		}
	}
}

func (v *validator) uniqueSafeNames(path string, names []string, max int) {
	if len(names) > max {
		v.add("%s: at most %d entries are allowed", path, max)
	}
	seen := map[string]bool{}
	for _, name := range names {
		if !safeName(name) {
			v.add("%s: %q is not a safe name", path, name)
			continue
		}
		if seen[name] {
			v.add("%s: duplicate value %q", path, name)
			continue
		}
		seen[name] = true
	}
}

func (v *validator) config(path string, cfg *client.WorkspaceConfig) {
	if cfg == nil {
		return
	}
	if cfg.DefaultOutputBranch != "" && !branchName(cfg.DefaultOutputBranch) {
		v.add("%s.defaultOutputBranch: %q is not a valid branch name", path, cfg.DefaultOutputBranch)
	}
	if len(cfg.PlacementLabels) > 64 {
		v.add("%s.placementLabels: at most 64 labels are allowed", path)
	}
	seen := map[string]bool{}
	for _, label := range cfg.PlacementLabels {
		if !placementLabelRE.MatchString(label) {
			v.add("%s.placementLabels: invalid placement label %q", path, label)
		}
		if seen[label] {
			v.add("%s.placementLabels: duplicate placement label %q", path, label)
		}
		seen[label] = true
	}
	if len(cfg.Variables) > 128 {
		v.add("%s.variables: at most 128 variables are allowed", path)
	}
	for k, val := range cfg.Variables {
		if !variableKeyRE.MatchString(k) {
			v.add("%s.variables: invalid variable name %q", path, k)
		}
		if looksLikeCredentialKey(k) || looksLikeCredentialValue(val) {
			v.add("%s.variables.%s: literal credential-looking config values are not allowed; use secret references", path, k)
		}
		if runeLen(val) > 4096 {
			v.add("%s.variables.%s: value exceeds 4096 characters", path, k)
		}
	}
	v.labels(path+".annotations", cfg.Annotations)
}

func (v *validator) policies(path string, p *client.WorkspacePolicies) {
	if p == nil {
		return
	}
	if p.Promotion != nil {
		switch p.Promotion.ValidationPolicy {
		case "", "require", "advisory":
		default:
			v.add("%s.promotion.validationPolicy: unsupported value %q", path, p.Promotion.ValidationPolicy)
		}
		for _, problem := range approvals.ValidatePolicyProblems(p.Promotion.ApprovalStages, p.Promotion.RiskGates) {
			v.add("%s.promotion.%s", path, problem)
		}
	}
	if p.Contracts != nil {
		switch p.Contracts.Enforcement {
		case "", "enforce", "advisory":
		default:
			v.add("%s.contracts.enforcement: unsupported value %q", path, p.Contracts.Enforcement)
		}
	}
	if p.Branches != nil {
		if len(p.Branches.ProtectedBranches) > 64 {
			v.add("%s.branches.protectedBranches: at most 64 branches are allowed", path)
		}
		seen := map[string]bool{}
		for _, branch := range p.Branches.ProtectedBranches {
			if !branchName(branch) {
				v.add("%s.branches.protectedBranches: %q is not a valid branch name", path, branch)
			}
			if seen[branch] {
				v.add("%s.branches.protectedBranches: duplicate branch %q", path, branch)
			}
			seen[branch] = true
		}
	}
}

func sortRiskCriteria(conds []client.WorkspaceRiskCondition) {
	for i := range conds {
		sort.Strings(conds[i].ActionIn)
		sort.Strings(conds[i].DownstreamPolicyIn)
		sort.Strings(conds[i].ValidationOutcomeIn)
	}
}

func (v *validator) quotaLimits(path string, l client.WorkspaceQuotaLimits) {
	if l.CPUMillis < 0 || l.MemoryBytes < 0 || l.DiskBytes < 0 || l.Concurrency < 0 || l.GPUs < 0 {
		v.add("%s: quota limits must be non-negative", path)
	}
	switch l.Admission {
	case "", "refuse", "queue":
	default:
		v.add("%s.admission: unsupported value %q", path, l.Admission)
	}
	if runeLen(l.Reason) > 512 {
		v.add("%s.reason exceeds 512 characters", path)
	}
}

func (v *validator) quotas(path string, q *client.WorkspaceQuotas) {
	if q == nil {
		return
	}
	switch q.DefaultAdmission {
	case "", "refuse", "queue":
	default:
		v.add("%s.defaultAdmission: unsupported value %q", path, q.DefaultAdmission)
	}
	if q.Limits != nil {
		v.quotaLimits(path+".limits", *q.Limits)
	}
	if len(q.Overrides) > 256 {
		v.add("%s.overrides: at most 256 overrides are allowed", path)
	}
	for i, o := range q.Overrides {
		opath := fmt.Sprintf("%s.overrides[%d]", path, i)
		switch o.Scope {
		case "project", "pipeline", "workspace", "environment":
		default:
			v.add("%s.scope: unsupported value %q", opath, o.Scope)
		}
		if !safeName(o.Name) {
			v.add("%s.name: %q is not a safe name", opath, o.Name)
		}
		if o.Priority < -1000 || o.Priority > 1000 {
			v.add("%s.priority: must be between -1000 and 1000", opath)
		}
		v.quotaLimits(opath+".limits", o.Limits)
		if runeLen(o.Reason) > 512 {
			v.add("%s.reason exceeds 512 characters", opath)
		}
	}
}

func (v *validator) retention(path string, r *client.WorkspaceRetention) {
	if r == nil {
		return
	}
	v.duration(path+".jobScratch", r.JobScratch)
	v.duration(path+".jobViews", r.JobViews)
	v.duration(path+".logs", r.Logs)
	v.duration(path+".terminalDeliveries", r.TerminalDeliveries)
	v.duration(path+".contractEvaluations", r.ContractEvaluations)
	if r.Events != nil {
		v.duration(path+".events.maxAge", r.Events.MaxAge)
		v.duration(path+".events.deliveryRetention", r.Events.DeliveryRetention)
		if r.Events.MaxBytes < 0 {
			v.add("%s.events.maxBytes: must be non-negative", path)
		}
	}
}

func (v *validator) attribution(path string, a *client.WorkspaceAttribution) {
	if a == nil {
		return
	}
	if runeLen(a.Owner) > 256 {
		v.add("%s.owner exceeds 256 characters", path)
	}
	if runeLen(a.Team) > 256 {
		v.add("%s.team exceeds 256 characters", path)
	}
	if runeLen(a.CostCenter) > 128 {
		v.add("%s.costCenter exceeds 128 characters", path)
	}
	if a.Budget != nil {
		if a.Budget.Currency != "" && !currencyRE.MatchString(a.Budget.Currency) {
			v.add("%s.budget.currency: must be a 3-letter uppercase currency code", path)
		}
		if a.Budget.MonthlyAmount < 0 || math.IsNaN(a.Budget.MonthlyAmount) || math.IsInf(a.Budget.MonthlyAmount, 0) {
			v.add("%s.budget.monthlyAmount: must be a non-negative finite number", path)
		}
	}
	v.labels(path+".labels", a.Labels)
}

func (v *validator) health(path string, h *client.WorkspaceHealth) {
	if h == nil {
		return
	}
	if runeLen(h.Owner) > 256 {
		v.add("%s.owner exceeds 256 characters", path)
	}
	if runeLen(h.Runbook) > 512 {
		v.add("%s.runbook exceeds 512 characters", path)
	}
	if h.QueueAgeWarningSeconds < 0 {
		v.add("%s.queueAgeWarningSeconds: must be non-negative", path)
	}
	if h.QueueAgeCriticalSeconds < 0 {
		v.add("%s.queueAgeCriticalSeconds: must be non-negative", path)
	}
	if h.QueueAgeCriticalSeconds > 0 && h.QueueAgeWarningSeconds > h.QueueAgeCriticalSeconds {
		v.add("%s.queueAgeWarningSeconds: must not exceed queueAgeCriticalSeconds", path)
	}
	if h.PipelineFailureThreshold != 0 && (h.PipelineFailureThreshold < 1 || h.PipelineFailureThreshold > 100) {
		v.add("%s.pipelineFailureThreshold: must be between 1 and 100", path)
	}
}
