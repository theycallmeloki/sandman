package client

// Quota wire contract: configurable CPU, memory, disk, concurrency, and GPU
// limits per fleet, project, and pipeline, with durable accounting and
// admission diagnostics. Shared by GET/PUT /api/v1/quotas,
// GET /api/v1/quotas/status, and the `sandman quotas` CLI verbs.
const QuotaSchemaVersion = 1

// QuotaLimits is one scope's limits. Zero means unlimited for that
// dimension. Admission is "refuse" or "queue" for an exceeded scope; empty
// inherits the config default.
type QuotaLimits struct {
	CPUMillis   int64  `json:"cpuMillis,omitempty"`
	MemoryBytes int64  `json:"memoryBytes,omitempty"`
	DiskBytes   int64  `json:"diskBytes,omitempty"`
	Concurrency int    `json:"concurrency,omitempty"`
	GPUs        int    `json:"gpus,omitempty"`
	Admission   string `json:"admission,omitempty"`
}

// QuotaOverride replaces a scope's configured limits. Overrides match
// Scope ("fleet"|"project"|"pipeline") and Name (empty for fleet); when
// multiple overrides match the same scope, the highest Priority wins and
// ties prefer the more specific scope (pipeline > project > fleet).
type QuotaOverride struct {
	Scope    string      `json:"scope"`
	Name     string      `json:"name,omitempty"`
	Priority int         `json:"priority,omitempty"`
	Limits   QuotaLimits `json:"limits"`
	Reason   string      `json:"reason,omitempty"`
}

// QuotaConfig is the durable quota configuration.
type QuotaConfig struct {
	SchemaVersion    int                    `json:"schemaVersion"`
	Enabled          bool                   `json:"enabled"`
	DefaultAdmission string                 `json:"defaultAdmission,omitempty"` // refuse | queue
	Fleet            QuotaLimits            `json:"fleet"`
	Projects         map[string]QuotaLimits `json:"projects,omitempty"`
	Pipelines        map[string]QuotaLimits `json:"pipelines,omitempty"`
	// Workspaces and Environments are additive scopes keyed by workspace
	// name and "workspace/environment" respectively.
	Workspaces   map[string]QuotaLimits `json:"workspaces,omitempty"`
	Environments map[string]QuotaLimits `json:"environments,omitempty"`
	Overrides    []QuotaOverride        `json:"overrides,omitempty"`
}

// QuotaUsage is aggregated active usage for a scope.
type QuotaUsage struct {
	CPUMillis   int64 `json:"cpuMillis"`
	MemoryBytes int64 `json:"memoryBytes"`
	DiskBytes   int64 `json:"diskBytes"`
	Concurrency int   `json:"concurrency"`
	GPUs        int   `json:"gpus"`
}

// QuotaActiveJob is one admitted reservation in accounting.
type QuotaActiveJob struct {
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

// QuotaWaitingJob is one job waiting on queue-mode admission.
type QuotaWaitingJob struct {
	JobID       string `json:"jobId"`
	Pipeline    string `json:"pipeline"`
	Project     string `json:"project,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	Environment string `json:"environment,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// QuotaDiagnostic reports an exceeded scope or admission failure.
type QuotaDiagnostic struct {
	Scope     string `json:"scope"` // fleet | workspace | environment | project | pipeline
	Name      string `json:"name,omitempty"`
	Dimension string `json:"dimension"` // cpuMillis | memoryBytes | diskBytes | concurrency | gpus
	Limit     int64  `json:"limit"`
	Usage     int64  `json:"usage"`
	Requested int64  `json:"requested,omitempty"`
	Admission string `json:"admission,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Message   string `json:"message,omitempty"`
}

// JobQuotaDecision is persisted on a job record when quota admission is
// evaluated. Status is admitted | queued | refused.
type JobQuotaDecision struct {
	SchemaVersion int               `json:"schemaVersion"`
	Status        string            `json:"status"`
	Enforced      bool              `json:"enforced"`
	Workspace     string            `json:"workspace,omitempty"`
	Environment   string            `json:"environment,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Diagnostics   []QuotaDiagnostic `json:"diagnostics,omitempty"`
}

// QuotaStatus is returned by GET/PUT /api/v1/quotas and
// GET /api/v1/quotas/status.
type QuotaStatus struct {
	SchemaVersion     int                    `json:"schemaVersion"`
	GeneratedAt       string                 `json:"generatedAt"`
	Enabled           bool                   `json:"enabled"`
	DefaultAdmission  string                 `json:"defaultAdmission"`
	Config            QuotaConfig            `json:"config"`
	FleetUsage        QuotaUsage             `json:"fleetUsage"`
	ProjectUsage      map[string]QuotaUsage  `json:"projectUsage,omitempty"`
	PipelineUsage     map[string]QuotaUsage  `json:"pipelineUsage,omitempty"`
	WorkspaceUsage    map[string]QuotaUsage  `json:"workspaceUsage,omitempty"`
	EnvironmentUsage  map[string]QuotaUsage  `json:"environmentUsage,omitempty"`
	WorkspaceLimits   map[string]QuotaLimits `json:"workspaceLimits,omitempty"`
	EnvironmentLimits map[string]QuotaLimits `json:"environmentLimits,omitempty"`
	ActiveJobs        []QuotaActiveJob       `json:"activeJobs"`
	WaitingJobs       []QuotaWaitingJob      `json:"waitingJobs"`
	Diagnostics       []QuotaDiagnostic      `json:"diagnostics"`
}

// Quotas fetches current quota config, accounting, and diagnostics.
func (c *Client) Quotas() (QuotaStatus, error) {
	var out QuotaStatus
	err := c.do("GET", "/api/v1/quotas/status", nil, &out)
	return out, err
}

// QuotaStatus fetches the quota status document.
func (c *Client) QuotaStatus() (QuotaStatus, error) {
	return c.Quotas()
}

// SetQuotas replaces the quota config after server validation and returns
// the updated status.
func (c *Client) SetQuotas(cfg QuotaConfig) (QuotaStatus, error) {
	var out QuotaStatus
	err := c.do("PUT", "/api/v1/quotas", cfg, &out)
	return out, err
}
