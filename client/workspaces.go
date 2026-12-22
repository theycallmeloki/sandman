package client

// Workspace and environment wire contract (ADR 0013). A workspace is an
// ownership and authorization boundary on one control plane; each named
// environment owns repositories, pipelines, deployments, runtime config,
// policies, quotas, retention declarations, attribution tags, and health
// scope. Definitions are declarative data validated strictly by the control
// plane and persisted under workspaces/.
//
// Shared by /api/v1/workspaces endpoints and the `sandman workspace` CLI.

import "net/url"

const (
	// WorkspaceSchemaVersion versions workspace API/state documents.
	WorkspaceSchemaVersion = 1
	// WorkspaceAPIVersion is the only supported workspace definition
	// apiVersion.
	WorkspaceAPIVersion = "sandman.workspaces/v1"
	// WorkspaceKind is the required workspace definition kind.
	WorkspaceKind = "Workspace"
	// DefaultWorkspaceName and DefaultEnvironmentName identify the implicit
	// workspace/environment that legacy unowned resources resolve to.
	DefaultWorkspaceName   = "default"
	DefaultEnvironmentName = "default"
)

// Workspace is one validated workspace definition.
type Workspace struct {
	APIVersion         string                          `json:"apiVersion"`
	Kind               string                          `json:"kind"`
	Name               string                          `json:"name"`
	DisplayName        string                          `json:"displayName,omitempty"`
	Description        string                          `json:"description,omitempty"`
	Labels             map[string]string               `json:"labels,omitempty"`
	DefaultEnvironment string                          `json:"defaultEnvironment,omitempty"`
	Environments       map[string]WorkspaceEnvironment `json:"environments"`
}

// WorkspaceEnvironment declares one operational slice of a workspace.
type WorkspaceEnvironment struct {
	Kind        string                `json:"kind"`
	Description string                `json:"description,omitempty"`
	Labels      map[string]string     `json:"labels,omitempty"`
	Repos       []string              `json:"repos,omitempty"`
	Pipelines   []string              `json:"pipelines,omitempty"`
	Deployments []WorkspaceDeployment `json:"deployments,omitempty"`
	Config      *WorkspaceConfig      `json:"config,omitempty"`
	Policies    *WorkspacePolicies    `json:"policies,omitempty"`
	Quotas      *WorkspaceQuotas      `json:"quotas,omitempty"`
	Retention   *WorkspaceRetention   `json:"retention,omitempty"`
	Attribution *WorkspaceAttribution `json:"attribution,omitempty"`
	Health      *WorkspaceHealth      `json:"health,omitempty"`
}

// WorkspaceDeployment binds a project deployment to an environment. Omitted
// pipelines/repos default to the project's applied resources.
type WorkspaceDeployment struct {
	Name        string   `json:"name"`
	Project     string   `json:"project"`
	Description string   `json:"description,omitempty"`
	Pipelines   []string `json:"pipelines,omitempty"`
	Repos       []string `json:"repos,omitempty"`
}

// WorkspaceConfig is non-secret runtime defaults for an environment.
type WorkspaceConfig struct {
	DefaultOutputBranch string            `json:"defaultOutputBranch,omitempty"`
	PlacementLabels     []string          `json:"placementLabels,omitempty"`
	Variables           map[string]string `json:"variables,omitempty"`
	Annotations         map[string]string `json:"annotations,omitempty"`
}

// WorkspacePolicies declares environment policy expectations.
type WorkspacePolicies struct {
	Promotion *WorkspacePromotionPolicy `json:"promotion,omitempty"`
	Contracts *WorkspaceContractPolicy  `json:"contracts,omitempty"`
	Quality   *WorkspaceQualityPolicy   `json:"quality,omitempty"`
	Branches  *WorkspaceBranchPolicy    `json:"branches,omitempty"`
	Jobs      *WorkspaceJobPolicy       `json:"jobs,omitempty"`
}

type WorkspacePromotionPolicy struct {
	ValidationPolicy string `json:"validationPolicy,omitempty"`
	AllowEmpty       bool   `json:"allowEmpty,omitempty"`
	AllowOverride    bool   `json:"allowOverride,omitempty"`
	RequireContracts bool   `json:"requireContracts,omitempty"`
	// ApprovalStages declares ordered human authorization stages. Stages are
	// activated only by matching risk gates; declaring stages without a
	// require-stage risk gate preserves legacy behavior.
	ApprovalStages []WorkspaceApprovalStage `json:"approvalStages,omitempty"`
	// RiskGates evaluate deterministic plan evidence and may block or require
	// an approval stage. Absent riskGates/approvalStages keeps legacy behavior.
	RiskGates []WorkspaceRiskGate `json:"riskGates,omitempty"`
}

type WorkspaceContractPolicy struct {
	Enforcement string `json:"enforcement,omitempty"`
}

type WorkspaceQualityPolicy struct {
	RequirePassing     *bool `json:"requirePassing,omitempty"`
	AllowPartialOutput *bool `json:"allowPartialOutput,omitempty"`
}

type WorkspaceBranchPolicy struct {
	ProtectedBranches []string `json:"protectedBranches,omitempty"`
	AllowDirectPushes *bool    `json:"allowDirectPushes,omitempty"`
}

type WorkspaceJobPolicy struct {
	AllowManualRun  *bool `json:"allowManualRun,omitempty"`
	AllowManualStop *bool `json:"allowManualStop,omitempty"`
}

// WorkspaceQuotas declares the environment quota scope.
type WorkspaceQuotas struct {
	Enabled          *bool                    `json:"enabled,omitempty"`
	DefaultAdmission string                   `json:"defaultAdmission,omitempty"`
	Limits           *WorkspaceQuotaLimits    `json:"limits,omitempty"`
	Overrides        []WorkspaceQuotaOverride `json:"overrides,omitempty"`
}

type WorkspaceQuotaLimits struct {
	CPUMillis   int64  `json:"cpuMillis,omitempty"`
	MemoryBytes int64  `json:"memoryBytes,omitempty"`
	DiskBytes   int64  `json:"diskBytes,omitempty"`
	Concurrency int    `json:"concurrency,omitempty"`
	GPUs        int    `json:"gpus,omitempty"`
	Admission   string `json:"admission,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type WorkspaceQuotaOverride struct {
	Scope    string               `json:"scope"`
	Name     string               `json:"name"`
	Priority int                  `json:"priority,omitempty"`
	Limits   WorkspaceQuotaLimits `json:"limits"`
	Reason   string               `json:"reason,omitempty"`
}

// WorkspaceRetention declares environment-scoped retention bounds.
type WorkspaceRetention struct {
	JobScratch          string                   `json:"jobScratch,omitempty"`
	JobViews            string                   `json:"jobViews,omitempty"`
	Logs                string                   `json:"logs,omitempty"`
	TerminalDeliveries  string                   `json:"terminalDeliveries,omitempty"`
	Events              *WorkspaceEventRetention `json:"events,omitempty"`
	ContractEvaluations string                   `json:"contractEvaluations,omitempty"`
}

type WorkspaceEventRetention struct {
	MaxAge            string `json:"maxAge,omitempty"`
	MaxBytes          int64  `json:"maxBytes,omitempty"`
	DeliveryRetention string `json:"deliveryRetention,omitempty"`
}

// WorkspaceAttribution declares inherited ownership/cost tags.
type WorkspaceAttribution struct {
	Owner      string            `json:"owner,omitempty"`
	Team       string            `json:"team,omitempty"`
	CostCenter string            `json:"costCenter,omitempty"`
	Budget     *WorkspaceBudget  `json:"budget,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

type WorkspaceBudget struct {
	Currency      string  `json:"currency,omitempty"`
	MonthlyAmount float64 `json:"monthlyAmount,omitempty"`
}

// WorkspaceHealth declares health scope and alert thresholds.
type WorkspaceHealth struct {
	Enabled                  *bool  `json:"enabled,omitempty"`
	Owner                    string `json:"owner,omitempty"`
	Runbook                  string `json:"runbook,omitempty"`
	QueueAgeWarningSeconds   int    `json:"queueAgeWarningSeconds,omitempty"`
	QueueAgeCriticalSeconds  int    `json:"queueAgeCriticalSeconds,omitempty"`
	PipelineFailureThreshold int    `json:"pipelineFailureThreshold,omitempty"`
	CheckDiskPressure        *bool  `json:"checkDiskPressure,omitempty"`
}

// WorkspaceOwner identifies the workspace/environment that owns a resource.
type WorkspaceOwner struct {
	Workspace   string `json:"workspace"`
	Environment string `json:"environment"`
}

// WorkspaceOwnership is the exclusive resource ownership index. Maps hold
// daemon-global repository, pipeline, and deployment names.
type WorkspaceOwnership struct {
	SchemaVersion int                       `json:"schemaVersion,omitempty"`
	Repos         map[string]WorkspaceOwner `json:"repos,omitempty"`
	Pipelines     map[string]WorkspaceOwner `json:"pipelines,omitempty"`
	Deployments   map[string]WorkspaceOwner `json:"deployments,omitempty"`
}

// WorkspaceDetail is the persisted workspace definition plus version
// metadata and its owned resources. The definition fields are embedded so
// the response document reads as the workspace itself.
type WorkspaceDetail struct {
	SchemaVersion int `json:"schemaVersion"`
	Workspace
	Version     int                `json:"version"`
	ContentHash string             `json:"contentHash"`
	CreatedAt   string             `json:"createdAt,omitempty"`
	UpdatedAt   string             `json:"updatedAt,omitempty"`
	Changed     bool               `json:"changed,omitempty"`
	Idempotent  bool               `json:"idempotent,omitempty"`
	Ownership   WorkspaceOwnership `json:"ownership"`
}

// WorkspaceList is returned by GET /api/v1/workspaces.
type WorkspaceList struct {
	SchemaVersion int               `json:"schemaVersion"`
	Workspaces    []WorkspaceDetail `json:"workspaces"`
}

// WorkspaceEnvironmentDetail is returned by
// GET /api/v1/workspaces/{name}/environments/{environment}.
type WorkspaceEnvironmentDetail struct {
	SchemaVersion int    `json:"schemaVersion"`
	Workspace     string `json:"workspace"`
	Environment   string `json:"environment"`
	WorkspaceEnvironment
	Ownership WorkspaceOwnership `json:"ownership"`
}

// WorkspaceAdoptRequest moves existing resource ownership to an
// environment. ExpectedOwner optionally pins the prior owner as a
// precondition.
type WorkspaceAdoptRequest struct {
	Environment   string          `json:"environment"`
	Repos         []string        `json:"repos,omitempty"`
	Pipelines     []string        `json:"pipelines,omitempty"`
	Deployments   []string        `json:"deployments,omitempty"`
	ExpectedOwner *WorkspaceOwner `json:"expectedOwner,omitempty"`
}

// WorkspaceAdoptResult reports one ownership adoption transaction.
type WorkspaceAdoptResult struct {
	SchemaVersion int             `json:"schemaVersion"`
	Workspace     WorkspaceDetail `json:"workspace"`
	Environment   string          `json:"environment"`
	Repos         []string        `json:"repos,omitempty"`
	Pipelines     []string        `json:"pipelines,omitempty"`
	Deployments   []string        `json:"deployments,omitempty"`
	Changed       bool            `json:"changed"`
	Idempotent    bool            `json:"idempotent"`
}

// WorkspaceOwnershipRecord is the resolved owner of one resource.
type WorkspaceOwnershipRecord struct {
	SchemaVersion int            `json:"schemaVersion"`
	Kind          string         `json:"kind"`
	Name          string         `json:"name"`
	Owner         WorkspaceOwner `json:"owner"`
	Implicit      bool           `json:"implicit,omitempty"`
}

// ListWorkspaces returns every workspace definition including the implicit
// default workspace.
func (c *Client) ListWorkspaces() (WorkspaceList, error) {
	var out WorkspaceList
	err := c.do("GET", "/api/v1/workspaces", nil, &out)
	return out, err
}

// GetWorkspace inspects one workspace definition and its ownership.
func (c *Client) GetWorkspace(name string) (WorkspaceDetail, error) {
	var out WorkspaceDetail
	err := c.do("GET", "/api/v1/workspaces/"+url.PathEscape(name), nil, &out)
	return out, err
}

// PutWorkspace validates and applies a workspace definition idempotently by
// canonical content hash.
func (c *Client) PutWorkspace(def Workspace) (WorkspaceDetail, error) {
	var out WorkspaceDetail
	err := c.do("PUT", "/api/v1/workspaces/"+url.PathEscape(def.Name), def, &out)
	return out, err
}

// DeleteWorkspace deletes an empty explicit workspace. detach explicitly
// releases any owned resources back to the implicit default owner without
// deleting repository or pipeline data.
func (c *Client) DeleteWorkspace(name string, detach bool) error {
	q := ""
	if detach {
		q = "?detach=1"
	}
	return c.do("DELETE", "/api/v1/workspaces/"+url.PathEscape(name)+q, nil, nil)
}

// AdoptWorkspaceResources transactionally assigns existing resources to an
// environment.
func (c *Client) AdoptWorkspaceResources(name string, req WorkspaceAdoptRequest) (WorkspaceAdoptResult, error) {
	var out WorkspaceAdoptResult
	err := c.do("POST", "/api/v1/workspaces/"+url.PathEscape(name)+"/adopt", req, &out)
	return out, err
}

// GetWorkspaceEnvironment returns one environment's owned resources,
// configuration, and policy declaration.
func (c *Client) GetWorkspaceEnvironment(name, environment string) (WorkspaceEnvironmentDetail, error) {
	var out WorkspaceEnvironmentDetail
	err := c.do("GET", "/api/v1/workspaces/"+url.PathEscape(name)+"/environments/"+url.PathEscape(environment), nil, &out)
	return out, err
}

// GetWorkspaceResourceOwner resolves a repository, pipeline, or deployment
// owner. Legacy unowned existing resources resolve to default/default with
// Implicit=true.
func (c *Client) GetWorkspaceResourceOwner(kind, name string) (WorkspaceOwnershipRecord, error) {
	var out WorkspaceOwnershipRecord
	err := c.do("GET", "/api/v1/ownership/"+url.PathEscape(kind)+"/"+url.PathEscape(name), nil, &out)
	return out, err
}

// WorkspaceHealthScope lists the owned resources included in an environment
// health view. Names are sorted deterministically.
type WorkspaceHealthScope struct {
	Workspace    string   `json:"workspace"`
	Environment  string   `json:"environment"`
	Repositories []string `json:"repositories"`
	Pipelines    []string `json:"pipelines"`
	Deployments  []string `json:"deployments"`
}

// WorkspaceEnvironmentHealth is the derived read-only health report for one
// workspace environment. It reuses the daemon health component shapes but
// filters pipelines, queue, deliveries, quotas, and alerts to resources owned
// by the environment. Unknown capacity remains explicitly unknown.
type WorkspaceEnvironmentHealth struct {
	SchemaVersion             int                      `json:"schemaVersion"`
	Workspace                 string                   `json:"workspace"`
	Environment               string                   `json:"environment"`
	Kind                      string                   `json:"kind,omitempty"`
	Enabled                   bool                     `json:"enabled"`
	Owner                     string                   `json:"owner,omitempty"`
	Runbook                   string                   `json:"runbook,omitempty"`
	GeneratedAt               string                   `json:"generatedAt"`
	Status                    string                   `json:"status"`
	Scope                     WorkspaceHealthScope     `json:"scope"`
	Pipelines                 PipelinesHealth          `json:"pipelines"`
	Queue                     QueueHealth              `json:"queue"`
	PendingDeliveries         int                      `json:"pendingDeliveries"`
	PendingCommitDeliveries   int                      `json:"pendingCommitDeliveries"`
	PendingTriggerDeliveries  int                      `json:"pendingTriggerDeliveries"`
	OldestUndeliveredRevision *UndeliveredRevision     `json:"oldestUndeliveredRevision"`
	QuotaEnabled              bool                     `json:"quotaEnabled"`
	QuotaActiveJobs           int                      `json:"quotaActiveJobs"`
	QuotaWaitingJobs          int                      `json:"quotaWaitingJobs"`
	Storage                   StorageHealth            `json:"storage"`
	DiskPressureState         string                   `json:"diskPressureState,omitempty"`
	AdmissionsPaused          bool                     `json:"admissionsPaused,omitempty"`
	Alerts                    []HealthAlert            `json:"alerts"`
	Issues                    []HealthIssue            `json:"issues"`
	PolicyWarnings            []string                 `json:"policyWarnings,omitempty"`
	Approvals                 *WorkspaceApprovalHealth `json:"approvals,omitempty"`
}

// WorkspaceApprovalHealth is the environment-scoped derived approval summary.
// Counts are read from durable approval records bound to the environment;
// OldestPendingAgeSeconds is omitted when no pending request exists and
// PolicyWarnings reports unreadable approval state explicitly rather than as
// zero.
type WorkspaceApprovalHealth struct {
	SchemaVersion           int      `json:"schemaVersion"`
	Pending                 int      `json:"pending"`
	Approved                int      `json:"approved"`
	Consumed                int      `json:"consumed"`
	Rejected                int      `json:"rejected"`
	Cancelled               int      `json:"cancelled"`
	Expired                 int      `json:"expired"`
	Invalidated             int      `json:"invalidated"`
	Revoked                 int      `json:"revoked"`
	OldestPendingCreatedAt  string   `json:"oldestPendingCreatedAt,omitempty"`
	OldestPendingAgeSeconds *int64   `json:"oldestPendingAgeSeconds,omitempty"`
	PolicyWarnings          []string `json:"policyWarnings,omitempty"`
}

// GetWorkspaceEnvironmentHealth fetches the derived read-only health view for
// one workspace environment.
func (c *Client) GetWorkspaceEnvironmentHealth(name, environment string) (WorkspaceEnvironmentHealth, error) {
	var out WorkspaceEnvironmentHealth
	err := c.do("GET", "/api/v1/workspaces/"+url.PathEscape(name)+"/environments/"+url.PathEscape(environment)+"/health", nil, &out)
	return out, err
}
