package client

// Opt-in shared object-store backend contracts. The authoritative object
// store remains the control plane's local CAS (repos/.objects); a configured
// shared backend is a derived, digest-addressed mirror with a resumable
// migration journal. See docs/operations/shared-object-storage.md.

const (
	ObjectStoreSchemaVersion        = 1
	ObjectStoreJournalSchemaVersion = 1

	ObjectStoreBackendFilesystem = "filesystem"

	ObjectStoreMigrationInProgress = "in_progress"
	ObjectStoreMigrationCompleted  = "completed"
	ObjectStoreMigrationFailed     = "failed"
	ObjectStoreMigrationRolledBack = "rolled_back"
)

// ObjectStoreConfig is the persisted opt-in configuration under
// <state>/objectstore/config.json. The zero value (and a missing file) is
// disabled, preserving existing local-only deployments unchanged.
type ObjectStoreConfig struct {
	SchemaVersion int    `json:"schemaVersion"`
	Enabled       bool   `json:"enabled"`
	Backend       string `json:"backend,omitempty"`
	Root          string `json:"root,omitempty"`
}

// ObjectStoreJournal is the durable, resumable CAS mirror migration progress
// journal under <state>/objectstore/migration.json. It is an operational hint,
// never authority over objects: replaying any object is idempotent because
// publication is write-once and verified.
type ObjectStoreJournal struct {
	SchemaVersion int    `json:"schemaVersion"`
	State         string `json:"state"`
	Backend       string `json:"backend,omitempty"`
	TargetID      string `json:"targetId,omitempty"`
	Cursor        string `json:"cursor,omitempty"`
	Scanned       int    `json:"scanned,omitempty"`
	Copied        int    `json:"copied,omitempty"`
	Skipped       int    `json:"skipped,omitempty"`
	Verified      int    `json:"verified,omitempty"`
	Failed        int    `json:"failed,omitempty"`
	LastError     string `json:"lastError,omitempty"`
	StartedAt     string `json:"startedAt,omitempty"`
	UpdatedAt     string `json:"updatedAt,omitempty"`
	CompletedAt   string `json:"completedAt,omitempty"`
}

// ObjectStoreStatus reports configuration and migration progress without
// exposing object digests or host paths beyond the operator-configured root.
type ObjectStoreStatus struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Enabled       bool                `json:"enabled"`
	Configured    bool                `json:"configured"`
	Config        ObjectStoreConfig   `json:"config"`
	Journal       *ObjectStoreJournal `json:"journal,omitempty"`
	JournalError  string              `json:"journalError,omitempty"`
}

// ObjectStoreMigrateRequest bounds one idempotent mirror backfill invocation.
// MaxObjects <= 0 scans all remaining local objects; Repair explicitly
// replaces a corrupt derived mirror object.
type ObjectStoreMigrateRequest struct {
	MaxObjects int  `json:"maxObjects,omitempty"`
	Repair     bool `json:"repair,omitempty"`
}

// ObjectStoreMigrateResult reports migration progress.
type ObjectStoreMigrateResult struct {
	SchemaVersion int                `json:"schemaVersion"`
	Journal       ObjectStoreJournal `json:"journal"`
	Done          bool               `json:"done"`
}

// ObjectStoreVerifyRequest bounds one mirror verification scan. Missing,
// corrupt, and extra digest samples are capped in the response with counts.
type ObjectStoreVerifyRequest struct {
	After       string `json:"after,omitempty"`
	MaxObjects  int    `json:"maxObjects,omitempty"`
	CheckExtras bool   `json:"checkExtras,omitempty"`
}

// ObjectStoreVerifyResult reports mirror parity against the local CAS.
type ObjectStoreVerifyResult struct {
	SchemaVersion int      `json:"schemaVersion"`
	Checked       int      `json:"checked"`
	Verified      int      `json:"verified"`
	Complete      bool     `json:"complete"`
	Missing       []string `json:"missing,omitempty"`
	MissingCount  int      `json:"missingCount"`
	Corrupt       []string `json:"corrupt,omitempty"`
	CorruptCount  int      `json:"corruptCount"`
	Extra         []string `json:"extra,omitempty"`
	ExtraCount    int      `json:"extraCount"`
}

// OK reports whether the scanned mirror slice matched local CAS.
func (r ObjectStoreVerifyResult) OK() bool {
	return r.Complete && r.MissingCount == 0 && r.CorruptCount == 0 && r.ExtraCount == 0
}

// ObjectStoreRollbackRequest disables/rolls back the derived mirror. Prune
// explicitly removes derived mirror keys absent from local CAS; local CAS is
// never modified.
type ObjectStoreRollbackRequest struct {
	Prune      bool   `json:"prune,omitempty"`
	After      string `json:"after,omitempty"`
	MaxObjects int    `json:"maxObjects,omitempty"`
}

// ObjectStorePruneResult reports bounded derived-mirror reconciliation.
type ObjectStorePruneResult struct {
	Scanned  int  `json:"scanned"`
	Removed  int  `json:"removed"`
	Complete bool `json:"complete"`
}

// ObjectStoreRollbackResult reports rollback journal state and optional prune.
type ObjectStoreRollbackResult struct {
	SchemaVersion int                    `json:"schemaVersion"`
	Journal       ObjectStoreJournal     `json:"journal"`
	Prune         ObjectStorePruneResult `json:"prune"`
}

// ObjectStoreStatus fetches the configured object-store status and journal.
func (c *Client) ObjectStoreStatus() (ObjectStoreStatus, error) {
	var out ObjectStoreStatus
	err := c.do("GET", "/api/v1/object-store/status", nil, &out)
	return out, err
}

// ObjectStoreConfig fetches the effective configuration and status.
func (c *Client) ObjectStoreConfig() (ObjectStoreStatus, error) {
	return c.ObjectStoreStatus()
}

// SetObjectStoreConfig validates and persists the opt-in configuration.
func (c *Client) SetObjectStoreConfig(cfg ObjectStoreConfig) (ObjectStoreStatus, error) {
	var out ObjectStoreStatus
	err := c.do("PUT", "/api/v1/object-store/config", cfg, &out)
	return out, err
}

// MigrateObjectStore runs or resumes the bounded CAS -> shared mirror backfill.
func (c *Client) MigrateObjectStore(req ObjectStoreMigrateRequest) (ObjectStoreMigrateResult, error) {
	var out ObjectStoreMigrateResult
	err := c.do("POST", "/api/v1/object-store/migrate", req, &out)
	return out, err
}

// VerifyObjectStore verifies mirror objects against local CAS digests.
func (c *Client) VerifyObjectStore(req ObjectStoreVerifyRequest) (ObjectStoreVerifyResult, error) {
	var out ObjectStoreVerifyResult
	err := c.do("POST", "/api/v1/object-store/verify", req, &out)
	return out, err
}

// RollbackObjectStore marks the derived mirror migration rolled back and
// optionally prunes stale mirror keys.
func (c *Client) RollbackObjectStore(req ObjectStoreRollbackRequest) (ObjectStoreRollbackResult, error) {
	var out ObjectStoreRollbackResult
	err := c.do("POST", "/api/v1/object-store/rollback", req, &out)
	return out, err
}
