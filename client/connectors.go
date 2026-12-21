package client

import (
	"fmt"
	"net/url"
)

// Source connector wire contract (ADR 0008, schema version 1): declarations,
// immutable versions, connector status, durable sync run records, and the
// control-plane client methods shared by the HTTP API and the
// `sandman connector` CLI verbs. Secret material is referenced only by name;
// no declaration, status, run record, or error carries a secret value.

// ConnectorSchemaVersion is the schema version of connector declaration,
// status, and run JSON documents.
const ConnectorSchemaVersion = 1

// ConnectorAPIVersion is the declaration apiVersion for v1 connectors.
const ConnectorAPIVersion = "sandman.connectors/v1"

// ConnectorKind is the declaration kind for v1 connectors.
const ConnectorKind = "Connector"

// ConnectorSecretRef is a secret binding: it names an existing control-plane
// secret. Inline literal credential fields are rejected at the schema layer.
type ConnectorSecretRef struct {
	SecretRef string `json:"secretRef"`
}

// ConnectorS3Credentials names the secrets used to authenticate S3-compatible
// object storage requests.
type ConnectorS3Credentials struct {
	AccessKeyID     *ConnectorSecretRef `json:"accessKeyId,omitempty"`
	SecretAccessKey *ConnectorSecretRef `json:"secretAccessKey,omitempty"`
	SessionToken    *ConnectorSecretRef `json:"sessionToken,omitempty"`
}

// ConnectorSourceAuth configures secret-referenced source authentication.
// HTTP API sources use Type/Header/Username/Token/Password. Cloud object-store
// sources use Mode plus provider-specific non-secret identifiers and secret
// references (credentials/clientSecret/sas/sharedKey). Inline credential
// values are rejected at the schema layer; each source type validates only
// its own subset of fields.
type ConnectorSourceAuth struct {
	// HTTP API authentication.
	Type     string              `json:"type,omitempty"` // bearer | basic | header | none
	Header   string              `json:"header,omitempty"`
	Username string              `json:"username,omitempty"`
	Token    *ConnectorSecretRef `json:"token,omitempty"`
	Password *ConnectorSecretRef `json:"password,omitempty"`

	// Cloud object storage authentication.
	Mode         string              `json:"mode,omitempty"`         // provider-specific credential mode
	Credentials  *ConnectorSecretRef `json:"credentials,omitempty"`  // service-account JSON / single secret
	TenantID     string              `json:"tenantId,omitempty"`     // Azure Entra tenant id (non-secret)
	ClientID     string              `json:"clientId,omitempty"`     // Azure Entra client id (non-secret)
	ClientSecret *ConnectorSecretRef `json:"clientSecret,omitempty"` // Azure Entra client secret
	SAS          *ConnectorSecretRef `json:"sas,omitempty"`          // Azure SAS token
	SharedKey    *ConnectorSecretRef `json:"sharedKey,omitempty"`    // Azure storage-account shared key
}

// ConnectorHTTPAuth is retained as an alias for existing callers; the shared
// auth struct carries the HTTP API fields unchanged.
type ConnectorHTTPAuth = ConnectorSourceAuth

// ConnectorHTTPPagination configures bounded HTTP API pagination.
type ConnectorHTTPPagination struct {
	Mode        string `json:"mode,omitempty"` // none | page | cursor | link
	PageParam   string `json:"pageParam,omitempty"`
	CursorParam string `json:"cursorParam,omitempty"`
	SizeParam   string `json:"sizeParam,omitempty"`
	PageSize    int    `json:"pageSize,omitempty"`
	StartPage   int    `json:"startPage,omitempty"`
	NextPath    string `json:"nextPath,omitempty"`
}

// ConnectorHTTPMapping selects records and maps source fields from a JSON
// API response. Paths use a bounded dot/bracket JSON path subset. Kafka
// record mapping uses Format and Fields (over the canonical record envelope).
type ConnectorHTTPMapping struct {
	ItemsPath   string            `json:"itemsPath,omitempty"`
	IDPath      string            `json:"idPath,omitempty"`
	DeletedPath string            `json:"deletedPath,omitempty"`
	Format      string            `json:"format,omitempty"`
	Fields      map[string]string `json:"fields,omitempty"`
}

// ConnectorKafkaSASL configures secret-referenced SASL authentication.
// Username is non-secret; Password must reference a daemon secret.
type ConnectorKafkaSASL struct {
	Mechanism string              `json:"mechanism,omitempty"` // PLAIN | SCRAM-SHA-256 | SCRAM-SHA-512
	Username  string              `json:"username,omitempty"`
	Password  *ConnectorSecretRef `json:"password,omitempty"`
}

// ConnectorKafkaTLS configures optional Kafka TLS verification and client
// certificates. CA/client cert/key fields are daemon secret names.
type ConnectorKafkaTLS struct {
	CACertSecretRef     string `json:"caCertSecretRef,omitempty"`
	ClientCertSecretRef string `json:"clientCertSecretRef,omitempty"`
	ClientKeySecretRef  string `json:"clientKeySecretRef,omitempty"`
	ServerName          string `json:"serverName,omitempty"`
}

// ConnectorKafkaSecurity configures Kafka transport security.
type ConnectorKafkaSecurity struct {
	Protocol string              `json:"protocol,omitempty"` // PLAINTEXT | SSL | SASL_PLAINTEXT | SASL_SSL
	SASL     *ConnectorKafkaSASL `json:"sasl,omitempty"`
	TLS      *ConnectorKafkaTLS  `json:"tls,omitempty"`
}

// ConnectorHTTPIncremental configures incremental polling with a durable
// high-water cursor sent as a query parameter on subsequent polls.
type ConnectorHTTPIncremental struct {
	CursorPath    string `json:"cursorPath,omitempty"`
	CursorParam   string `json:"cursorParam,omitempty"`
	InitialCursor string `json:"initialCursor,omitempty"`
}

// ConnectorPostgresExtraction describes a bounded read-only extraction.
type ConnectorPostgresExtraction struct {
	Mode              string   `json:"mode,omitempty"`
	Query             string   `json:"query"`
	OrderBy           []string `json:"orderBy,omitempty"`
	PrimaryKey        []string `json:"primaryKey,omitempty"`
	Overlap           string   `json:"overlap,omitempty"`
	PageSize          int      `json:"pageSize,omitempty"`
	MaxRowsPerCommit  int      `json:"maxRowsPerCommit,omitempty"`
	MaxBytesPerCommit int64    `json:"maxBytesPerCommit,omitempty"`
	OutputFormat      string   `json:"outputFormat,omitempty"`
}

// ConnectorSource is a source declaration. The fields belonging to a source
// type other than Type are rejected by validation.
type ConnectorSource struct {
	Type string `json:"type"`

	// Parquet/Arrow dataset files. Path names one file or a directory tree;
	// Include/Exclude filter relative path components.
	Path      string `json:"path,omitempty"`
	Format    string `json:"format,omitempty"` // parquet | arrow | auto
	BatchRows int    `json:"batchRows,omitempty"`

	// S3-compatible and cloud object storage. Project (GCS), Account/Container
	// (Azure Blob), and Auth are provider-specific and rejected for types that
	// do not use them.
	Project   string `json:"project,omitempty"`
	Account   string `json:"account,omitempty"`
	Container string `json:"container,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	// Include/Exclude are path-component globs shared by S3 object keys and
	// dataset relative file paths.
	Include           []string                `json:"include,omitempty"`
	Exclude           []string                `json:"exclude,omitempty"`
	PathStyle         bool                    `json:"pathStyle,omitempty"`
	Versioning        string                  `json:"versioning,omitempty"`
	OnDelete          string                  `json:"onDelete,omitempty"`
	MaxObjectBytes    int64                   `json:"maxObjectBytes,omitempty"`
	AllowInsecureHTTP bool                    `json:"allowInsecureHttp,omitempty"`
	Credentials       *ConnectorS3Credentials `json:"credentials,omitempty"`

	// PostgreSQL.
	Host            string                       `json:"host,omitempty"`
	Port            int                          `json:"port,omitempty"`
	Database        string                       `json:"database,omitempty"`
	SSLMode         string                       `json:"sslMode,omitempty"`
	CACertSecretRef string                       `json:"caCertSecretRef,omitempty"`
	Username        string                       `json:"username,omitempty"`
	Password        *ConnectorSecretRef          `json:"password,omitempty"`
	Extraction      *ConnectorPostgresExtraction `json:"extraction,omitempty"`

	// HTTP API polling source. Headers are static non-secret request headers;
	// credentials live only in secret-referenced Auth fields.
	URL              string                    `json:"url,omitempty"`
	Method           string                    `json:"method,omitempty"`
	Headers          map[string]string         `json:"headers,omitempty"`
	Auth             *ConnectorSourceAuth      `json:"auth,omitempty"`
	Pagination       *ConnectorHTTPPagination  `json:"pagination,omitempty"`
	Mapping          *ConnectorHTTPMapping     `json:"mapping,omitempty"`
	Incremental      *ConnectorHTTPIncremental `json:"incremental,omitempty"`
	RequestTimeout   string                    `json:"requestTimeout,omitempty"`
	MaxResponseBytes int64                     `json:"maxResponseBytes,omitempty"`

	// Kafka/Redpanda event ingestion. Brokers is a bounded bootstrap list,
	// Topic is consumed from every assigned partition, and ConsumerGroup names
	// the consumer group. Security carries secret-referenced SASL/TLS
	// settings; Mapping shares Format/Fields with record materialization.
	Brokers               []string                `json:"brokers,omitempty"`
	Topic                 string                  `json:"topic,omitempty"`
	ConsumerGroup         string                  `json:"consumerGroup,omitempty"`
	InitialOffset         string                  `json:"initialOffset,omitempty"` // earliest | latest
	OffsetMode            string                  `json:"offsetMode,omitempty"`    // checkpoint | broker
	GroupSessionTimeout   string                  `json:"groupSessionTimeout,omitempty"`
	GroupRebalanceTimeout string                  `json:"groupRebalanceTimeout,omitempty"`
	PollTimeout           string                  `json:"pollTimeout,omitempty"`
	MaxRecordsPerBatch    int                     `json:"maxRecordsPerBatch,omitempty"`
	MaxBytesPerBatch      int64                   `json:"maxBytesPerBatch,omitempty"`
	OnMalformed           string                  `json:"onMalformed,omitempty"` // fail | skip
	Security              *ConnectorKafkaSecurity `json:"security,omitempty"`

	// Hugging Face Hub datasets/models. Endpoint, Prefix, Include, Exclude,
	// MaxObjectBytes, and AllowInsecureHTTP are shared with S3; Token names
	// an optional secret reference and is never an inline value.
	RepoType string              `json:"repoType,omitempty"` // dataset | model
	RepoID   string              `json:"repoId,omitempty"`
	Revision string              `json:"revision,omitempty"`
	Token    *ConnectorSecretRef `json:"token,omitempty"`
}

// ConnectorTarget is the single repository branch and tree prefix a connector
// publishes into.
type ConnectorTarget struct {
	Repository   string `json:"repository"`
	Branch       string `json:"branch"`
	PathPrefix   string `json:"pathPrefix,omitempty"`
	ManifestPath string `json:"manifestPath,omitempty"`
}

// ConnectorSchedule declares when a connector syncs.
type ConnectorSchedule struct {
	Mode     string `json:"mode,omitempty"` // manual | interval | cron
	Interval string `json:"interval,omitempty"`
	Cron     string `json:"cron,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	Jitter   string `json:"jitter,omitempty"`
}

// ConnectorRetryPolicy bounds retries within a sync run.
type ConnectorRetryPolicy struct {
	MaxAttempts    int    `json:"maxAttempts,omitempty"`
	InitialBackoff string `json:"initialBackoff,omitempty"`
	MaxBackoff     string `json:"maxBackoff,omitempty"`
}

// ConnectorPolicy bounds run lifetime, retries, and automatic pause.
type ConnectorPolicy struct {
	Timeout                       string               `json:"timeout,omitempty"`
	Retry                         ConnectorRetryPolicy `json:"retry,omitempty"`
	PauseAfterConsecutiveFailures int                  `json:"pauseAfterConsecutiveFailures,omitempty"`
}

// ConnectorLimits bounds listing/extraction and staged bytes.
type ConnectorLimits struct {
	MaxPages   int   `json:"maxPages,omitempty"`
	MaxObjects int   `json:"maxObjects,omitempty"`
	MaxBytes   int64 `json:"maxBytes,omitempty"`
}

// Connector is the canonical v1 connector declaration (apiVersion
// sandman.connectors/v1, kind Connector).
type Connector struct {
	APIVersion  string             `json:"apiVersion"`
	Kind        string             `json:"kind"`
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Source      ConnectorSource    `json:"source"`
	Target      ConnectorTarget    `json:"target"`
	Schedule    *ConnectorSchedule `json:"schedule,omitempty"`
	Policy      *ConnectorPolicy   `json:"policy,omitempty"`
	Limits      *ConnectorLimits   `json:"limits,omitempty"`
}

// ConnectorDiagnostic is one validation finding from a declaration parse.
type ConnectorDiagnostic struct {
	Code    string `json:"code"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// ConnectorReport is the stable JSON validation report (schemaVersion 1).
type ConnectorReport struct {
	SchemaVersion      int                   `json:"schemaVersion"`
	Valid              bool                  `json:"valid"`
	Name               string                `json:"name,omitempty"`
	APIVersion         string                `json:"apiVersion,omitempty"`
	Kind               string                `json:"kind,omitempty"`
	SourceType         string                `json:"sourceType,omitempty"`
	SpecHash           string                `json:"specHash,omitempty"`
	SourceIdentityHash string                `json:"sourceIdentityHash,omitempty"`
	Diagnostics        []ConnectorDiagnostic `json:"diagnostics"`
}

// ConnectorInfo is the persisted connector definition metadata returned by
// create/list/inspect/update/pause/resume.
type ConnectorInfo struct {
	SchemaVersion      int       `json:"schemaVersion"`
	Name               string    `json:"name"`
	Description        string    `json:"description,omitempty"`
	Version            int       `json:"version"`
	SpecHash           string    `json:"specHash"`
	SourceIdentityHash string    `json:"sourceIdentityHash"`
	SourceType         string    `json:"sourceType"`
	Enabled            bool      `json:"enabled"`
	Paused             bool      `json:"paused"`
	CreatedAt          string    `json:"createdAt"`
	UpdatedAt          string    `json:"updatedAt"`
	Definition         Connector `json:"definition"`
}

// ConnectorList is the versioned list response.
type ConnectorList struct {
	SchemaVersion int             `json:"schemaVersion"`
	Connectors    []ConnectorInfo `json:"connectors"`
}

// ConnectorSecretStatus is the last resolution outcome for one referenced
// secret. It never carries the secret value.
type ConnectorSecretStatus struct {
	Name     string `json:"name"`
	Field    string `json:"field"`
	Resolved bool   `json:"resolved"`
	Outcome  string `json:"outcome"` // resolved | secret_missing | credentials_unavailable
	Message  string `json:"message,omitempty"`
}

// ConnectorScheduleStatus is the serialized schedule view in status.
type ConnectorScheduleStatus struct {
	Mode      string `json:"mode,omitempty"`
	Interval  string `json:"interval,omitempty"`
	Cron      string `json:"cron,omitempty"`
	Timezone  string `json:"timezone,omitempty"`
	Jitter    string `json:"jitter,omitempty"`
	NextRunAt string `json:"nextRunAt,omitempty"`
	LastSlot  string `json:"lastSlot,omitempty"`
}

// ConnectorCheckpointSummary is the redacted checkpoint view in status. Raw
// opaque cursor values are reduced to typed metadata keys.
type ConnectorCheckpointSummary struct {
	SchemaVersion           int                 `json:"schemaVersion,omitempty"`
	DefinitionVersion       int                 `json:"definitionVersion,omitempty"`
	CommittedManifestDigest string              `json:"committedManifestDigest,omitempty"`
	CommittedHead           string              `json:"committedHead,omitempty"`
	LastRunID               string              `json:"lastRunId,omitempty"`
	UpdatedAt               string              `json:"updatedAt,omitempty"`
	CursorMetadata          map[string]string   `json:"cursorMetadata,omitempty"`
	LastChangeCounts        *ConnectorRunCounts `json:"lastChangeCounts,omitempty"`
}

// ConnectorReason is a structured blocked/error reason.
type ConnectorReason struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ConnectorStatus is the deterministic, redacted connector status document.
type ConnectorStatus struct {
	SchemaVersion       int                        `json:"schemaVersion"`
	Name                string                     `json:"name"`
	Description         string                     `json:"description,omitempty"`
	Enabled             bool                       `json:"enabled"`
	Paused              bool                       `json:"paused"`
	State               string                     `json:"state"` // idle | syncing | paused | blocked | error | needs_reset
	Version             int                        `json:"version"`
	SpecHash            string                     `json:"specHash"`
	SourceIdentityHash  string                     `json:"sourceIdentityHash"`
	SourceType          string                     `json:"sourceType"`
	Target              ConnectorTarget            `json:"target"`
	Schedule            ConnectorScheduleStatus    `json:"schedule"`
	ActiveRunID         string                     `json:"activeRunId,omitempty"`
	ActivePhase         string                     `json:"activePhase,omitempty"`
	LastSuccessRunID    string                     `json:"lastSuccessRunId,omitempty"`
	LastSuccessAt       string                     `json:"lastSuccessAt,omitempty"`
	LastFailureRunID    string                     `json:"lastFailureRunId,omitempty"`
	LastFailureAt       string                     `json:"lastFailureAt,omitempty"`
	ConsecutiveFailures int                        `json:"consecutiveFailures"`
	Checkpoint          ConnectorCheckpointSummary `json:"checkpoint"`
	Secrets             []ConnectorSecretStatus    `json:"secrets"`
	BlockedReason       *ConnectorReason           `json:"blockedReason,omitempty"`
	LastError           *ConnectorReason           `json:"lastError,omitempty"`
	Warnings            []string                   `json:"warnings,omitempty"`
	UpdatedAt           string                     `json:"updatedAt,omitempty"`
}

// ConnectorRunBounds is the redacted bounds snapshot frozen into a run.
type ConnectorRunBounds struct {
	MaxPages   int    `json:"maxPages,omitempty"`
	MaxObjects int    `json:"maxObjects,omitempty"`
	MaxBytes   int64  `json:"maxBytes,omitempty"`
	Timeout    string `json:"timeout,omitempty"`
}

// ConnectorRunCounts reports listed/unchanged/added/modified/deleted counts.
type ConnectorRunCounts struct {
	Listed    int   `json:"listed,omitempty"`
	Unchanged int   `json:"unchanged,omitempty"`
	Added     int   `json:"added,omitempty"`
	Modified  int   `json:"modified,omitempty"`
	Deleted   int   `json:"deleted,omitempty"`
	Rows      int   `json:"rows,omitempty"`
	Files     int   `json:"files,omitempty"`
	Bytes     int64 `json:"bytes,omitempty"`
}

// ConnectorRunError is the redacted terminal error of a run.
type ConnectorRunError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// ConnectorRun is one durable sync attempt record (schemaVersion 1).
type ConnectorRun struct {
	SchemaVersion      int                `json:"schemaVersion"`
	RunID              string             `json:"runId"`
	Connector          string             `json:"connector"`
	Trigger            string             `json:"trigger"`
	DefinitionVersion  int                `json:"definitionVersion"`
	SpecHash           string             `json:"specHash"`
	SourceIdentityHash string             `json:"sourceIdentityHash"`
	LeaseOwner         string             `json:"leaseOwner,omitempty"`
	State              string             `json:"state"` // queued | planning | staging | ready | committing | checkpointed | succeeded | failed | cancelled
	IdempotencyKey     string             `json:"idempotencyKey,omitempty"`
	RequestHash        string             `json:"requestHash,omitempty"`
	Attempts           int                `json:"attempts"`
	Bounds             ConnectorRunBounds `json:"bounds,omitempty"`
	Counts             ConnectorRunCounts `json:"counts"`
	TargetCommit       string             `json:"targetCommit,omitempty"`
	BranchHeadBefore   string             `json:"branchHeadBefore,omitempty"`
	BranchHeadAfter    string             `json:"branchHeadAfter,omitempty"`
	Error              *ConnectorRunError `json:"error,omitempty"`
	CreatedAt          string             `json:"createdAt"`
	StartedAt          string             `json:"startedAt,omitempty"`
	UpdatedAt          string             `json:"updatedAt"`
	FinishedAt         string             `json:"finishedAt,omitempty"`
}

// ConnectorRunList is the versioned run history response.
type ConnectorRunList struct {
	SchemaVersion int            `json:"schemaVersion"`
	Runs          []ConnectorRun `json:"runs"`
}

// ConnectorRunRequest is the manual run request body.
type ConnectorRunRequest struct {
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	Wait           bool   `json:"wait,omitempty"`
	Timeout        string `json:"timeout,omitempty"`
}

// CreateConnector validates and persists a new connector declaration.
func (c *Client) CreateConnector(decl Connector) (ConnectorInfo, error) {
	var out ConnectorInfo
	err := c.do("POST", "/api/v1/connectors", decl, &out)
	return out, err
}

// ListConnectors lists connector definitions.
func (c *Client) ListConnectors() (ConnectorList, error) {
	var out ConnectorList
	err := c.do("GET", "/api/v1/connectors", nil, &out)
	return out, err
}

// InspectConnector returns a connector definition and metadata.
func (c *Client) InspectConnector(name string) (ConnectorInfo, error) {
	var out ConnectorInfo
	err := c.do("GET", "/api/v1/connectors/"+url.PathEscape(name), nil, &out)
	return out, err
}

// UpdateConnector replaces a connector declaration, archiving a new immutable
// version. idempotencyKey makes a retried update return the prior result.
func (c *Client) UpdateConnector(name string, decl Connector, idempotencyKey string) (ConnectorInfo, error) {
	var out ConnectorInfo
	p := "/api/v1/connectors/" + url.PathEscape(name)
	if idempotencyKey != "" {
		p += "?idempotencyKey=" + url.QueryEscape(idempotencyKey)
	}
	err := c.do("PUT", p, decl, &out)
	return out, err
}

// DeleteConnector removes a connector definition and its state.
func (c *Client) DeleteConnector(name string) error {
	return c.do("DELETE", "/api/v1/connectors/"+url.PathEscape(name), nil, nil)
}

// ConnectorStatus fetches the redacted status document for a connector.
func (c *Client) ConnectorStatus(name string) (ConnectorStatus, error) {
	var out ConnectorStatus
	err := c.do("GET", "/api/v1/connectors/"+url.PathEscape(name)+"/status", nil, &out)
	return out, err
}

// RunConnector requests a manual connector sync.
func (c *Client) RunConnector(name string, req ConnectorRunRequest) (ConnectorRun, error) {
	var out ConnectorRun
	err := c.do("POST", "/api/v1/connectors/"+url.PathEscape(name)+"/run", req, &out)
	return out, err
}

// ConnectorRuns lists run history for a connector (newest first).
func (c *Client) ConnectorRuns(name string, limit int) (ConnectorRunList, error) {
	var out ConnectorRunList
	p := "/api/v1/connectors/" + url.PathEscape(name) + "/runs"
	if limit > 0 {
		p += "?limit=" + fmt.Sprint(limit)
	}
	err := c.do("GET", p, nil, &out)
	return out, err
}

// ConnectorRun fetches one durable run record.
func (c *Client) ConnectorRun(name, runID string) (ConnectorRun, error) {
	var out ConnectorRun
	err := c.do("GET", "/api/v1/connectors/"+url.PathEscape(name)+"/runs/"+url.PathEscape(runID), nil, &out)
	return out, err
}

// CancelConnector requests cancellation of the active sync run.
func (c *Client) CancelConnector(name string) (ConnectorRun, error) {
	var out ConnectorRun
	err := c.do("POST", "/api/v1/connectors/"+url.PathEscape(name)+"/cancel", nil, &out)
	return out, err
}

// PauseConnector pauses scheduled and manual admissions.
func (c *Client) PauseConnector(name string) (ConnectorInfo, error) {
	var out ConnectorInfo
	err := c.do("POST", "/api/v1/connectors/"+url.PathEscape(name)+"/pause", nil, &out)
	return out, err
}

// ResumeConnector resumes scheduling and manual runs.
func (c *Client) ResumeConnector(name string) (ConnectorInfo, error) {
	var out ConnectorInfo
	err := c.do("POST", "/api/v1/connectors/"+url.PathEscape(name)+"/resume", nil, &out)
	return out, err
}

// ResetConnectorCheckpoint clears the checkpoint after explicit confirmation.
func (c *Client) ResetConnectorCheckpoint(name string, confirm bool) (ConnectorStatus, error) {
	body := map[string]any{"confirm": confirm}
	var out ConnectorStatus
	err := c.do("POST", "/api/v1/connectors/"+url.PathEscape(name)+"/reset-checkpoint", body, &out)
	return out, err
}
