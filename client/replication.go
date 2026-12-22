package client

// Cross-installation dataset replication wire contract (schemaVersion 1,
// protocol sandman-replication/1). See docs/guides/dataset-replication.md and
// docs/architecture/dataset-replication-and-trust.md.
//
// The selected path is one-way, single-writer, pull-based replication of
// immutable origin-qualified dataset revisions with pinned peer trust,
// signed manifests, verified object transfer, provenance sidecars, explicit
// local materialization, and conflict/tombstone reporting. It never
// replicates secrets, jobs, logs, workers, quotas, events, or backups, and it
// never auto-promotes or trusts source assessments as local eligibility.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const (
	// ReplicationSchemaVersion is the schema version of replication records,
	// manifests, requests, responses, and status documents.
	ReplicationSchemaVersion = 1
	// ReplicationProtocol is the only supported replication protocol.
	ReplicationProtocol = "sandman-replication/1"
)

// ReplicationSignature is an Ed25519 signature over canonical JSON of the
// signed payload (the payload with its signature field omitted).
type ReplicationSignature struct {
	Alg   string `json:"alg"`
	KeyID string `json:"keyId"`
	Sig   string `json:"sig"`
}

// ReplicationInstallationKey is one public installation signing key.
type ReplicationInstallationKey struct {
	KeyID       string `json:"keyId"`
	Alg         string `json:"alg"`
	PublicKey   string `json:"publicKey"`
	Fingerprint string `json:"fingerprint"`
	Status      string `json:"status,omitempty"`
	CreatedAt   string `json:"createdAt,omitempty"`
}

// ReplicationLimits bounds a link or installation. Zero values select the
// documented safe defaults where applicable; negative values are rejected.
type ReplicationLimits struct {
	MaxManifestBytes       int64  `json:"maxManifestBytes,omitempty"`
	MaxBytesPerSync        int64  `json:"maxBytesPerSync,omitempty"`
	MaxObjectsPerSync      int    `json:"maxObjectsPerSync,omitempty"`
	MaxObjectBytes         int64  `json:"maxObjectBytes,omitempty"`
	MaxStoredReplicaBytes  int64  `json:"maxStoredReplicaBytes,omitempty"`
	MaxCommitsPerSync      int    `json:"maxCommitsPerSync,omitempty"`
	MaxEvidencePerSync     int    `json:"maxEvidencePerSync,omitempty"`
	MaxConcurrentTransfers int    `json:"maxConcurrentTransfers,omitempty"`
	Timeout                string `json:"timeout,omitempty"`
}

// ReplicationInstallation is the public installation identity record. It
// carries no private key material.
type ReplicationInstallation struct {
	SchemaVersion  int                          `json:"schemaVersion"`
	InstallationID string                       `json:"installationId"`
	Protocols      []string                     `json:"protocols"`
	Capabilities   []string                     `json:"capabilities"`
	Keys           []ReplicationInstallationKey `json:"keys"`
	Limits         ReplicationLimits            `json:"limits,omitempty"`
}

// ReplicationDescriptor is the signed source descriptor.
type ReplicationDescriptor struct {
	SchemaVersion int                     `json:"schemaVersion"`
	Protocol      string                  `json:"protocol"`
	Installation  ReplicationInstallation `json:"installation"`
	Signature     ReplicationSignature    `json:"signature"`
}

// ReplicationTLSConfig pins optional TLS expectations for a source endpoint.
type ReplicationTLSConfig struct {
	Mode             string `json:"mode,omitempty"` // system-ca | pinned-cert
	PinnedCertSHA256 string `json:"pinnedCertSha256,omitempty"`
	CAFile           string `json:"caFile,omitempty"`
}

// ReplicationPinnedKey is one out-of-band enrolled public key.
type ReplicationPinnedKey struct {
	KeyID       string `json:"keyId"`
	Alg         string `json:"alg"`
	PublicKey   string `json:"publicKey"`
	Fingerprint string `json:"fingerprint"`
	ValidFrom   string `json:"validFrom,omitempty"`
	Revoked     bool   `json:"revoked,omitempty"`
}

// ReplicationPeer is a destination-side pinned source peer record.
type ReplicationPeer struct {
	SchemaVersion  int                    `json:"schemaVersion"`
	PeerID         string                 `json:"peerId,omitempty"`
	InstallationID string                 `json:"installationId"`
	Endpoint       string                 `json:"endpoint"`
	PinnedKeys     []ReplicationPinnedKey `json:"pinnedKeys"`
	TLS            ReplicationTLSConfig   `json:"tls,omitempty"`
	TokenSecretRef string                 `json:"tokenSecretRef,omitempty"`
	RevokedAt      string                 `json:"revokedAt,omitempty"`
	CreatedAt      string                 `json:"createdAt,omitempty"`
}

// ReplicationGrantRequest creates a source-side scoped read-only peer grant.
// The token value is resolved from TokenSecretRef on the source and only its
// SHA-256 hash is persisted; the value is never returned or logged.
type ReplicationGrantRequest struct {
	SchemaVersion      int      `json:"schemaVersion,omitempty"`
	ID                 string   `json:"id,omitempty"`
	PeerInstallationID string   `json:"peerInstallationId,omitempty"`
	TokenSecretRef     string   `json:"tokenSecretRef,omitempty"`
	Repos              []string `json:"repos"`
	Refs               []string `json:"refs,omitempty"`
	Evidence           []string `json:"evidence,omitempty"`
	ExpiresAt          string   `json:"expiresAt,omitempty"`
}

// ReplicationGrant is the public source grant metadata (no token hash).
type ReplicationGrant struct {
	SchemaVersion      int      `json:"schemaVersion"`
	ID                 string   `json:"id"`
	PeerInstallationID string   `json:"peerInstallationId,omitempty"`
	TokenSecretRef     string   `json:"tokenSecretRef,omitempty"`
	Repos              []string `json:"repos"`
	Refs               []string `json:"refs,omitempty"`
	Evidence           []string `json:"evidence,omitempty"`
	ExpiresAt          string   `json:"expiresAt,omitempty"`
	Revoked            bool     `json:"revoked,omitempty"`
	CreatedAt          string   `json:"createdAt,omitempty"`
}

// ReplicationRepoMapping maps one source repository to a destination replica.
type ReplicationRepoMapping struct {
	SourceRepo   string   `json:"sourceRepo"`
	Replica      string   `json:"replica"`
	Refs         []string `json:"refs,omitempty"`
	Evidence     []string `json:"evidence,omitempty"`
	FollowBranch bool     `json:"followBranch,omitempty"`
}

// ReplicationPolicy is the destination conflict/tombstone/trust policy.
type ReplicationPolicy struct {
	OnIdentityConflict      string `json:"onIdentityConflict,omitempty"`
	OnDivergence            string `json:"onDivergence,omitempty"`
	OnTombstone             string `json:"onTombstone,omitempty"`
	AllowSourceRewind       bool   `json:"allowSourceRewind,omitempty"`
	AcceptSourceAssessments bool   `json:"acceptSourceAssessments,omitempty"`
}

// ReplicationRetry bounds retries (informational for the selected path).
type ReplicationRetry struct {
	MaxAttempts    int    `json:"maxAttempts,omitempty"`
	InitialBackoff string `json:"initialBackoff,omitempty"`
	MaxBackoff     string `json:"maxBackoff,omitempty"`
}

// ReplicationLink is a destination-owned pull link configuration.
type ReplicationLink struct {
	SchemaVersion      int                      `json:"schemaVersion"`
	ID                 string                   `json:"id"`
	Direction          string                   `json:"direction"`
	PeerID             string                   `json:"peerId,omitempty"`
	PeerInstallationID string                   `json:"peerInstallationId"`
	Repos              []ReplicationRepoMapping `json:"repos"`
	Policy             ReplicationPolicy        `json:"policy,omitempty"`
	Limits             ReplicationLimits        `json:"limits,omitempty"`
	Retry              ReplicationRetry         `json:"retry,omitempty"`
	Enabled            bool                     `json:"enabled"`
	CreatedAt          string                   `json:"createdAt,omitempty"`
}

// ReplicationExportRequest asks the source for an immutable signed manifest.
type ReplicationExportRequest struct {
	SchemaVersion int               `json:"schemaVersion"`
	Protocol      string            `json:"protocol"`
	Repo          string            `json:"repo"`
	Refs          []string          `json:"refs"`
	Evidence      []string          `json:"evidence,omitempty"`
	KnownCommits  map[string]string `json:"knownCommits,omitempty"`
}

// ReplicationCommitRecord is the canonical replicated commit record mirroring
// internal/store.CommitRec without importing store into the wire contract.
type ReplicationCommitRecord struct {
	ID              string                `json:"id"`
	Repo            string                `json:"repo"`
	Branch          string                `json:"branch"`
	Description     string                `json:"description,omitempty"`
	ParentID        string                `json:"parentId,omitempty"`
	Started         bool                  `json:"started"`
	CreatedAt       string                `json:"createdAt,omitempty"`
	Finished        bool                  `json:"finished"`
	Empty           bool                  `json:"empty"`
	Ops             []ReplicationCommitOp `json:"ops,omitempty"`
	Provenance      []string              `json:"provenance,omitempty"`
	Lifecycle       string                `json:"lifecycle,omitempty"`
	LifecycleReason string                `json:"lifecycleReason,omitempty"`
	LifecycleAt     string                `json:"lifecycleAt,omitempty"`
	ManagedJobID    string                `json:"managedJobId,omitempty"`
	ManagedPipeline string                `json:"managedPipeline,omitempty"`
}

// ReplicationCommitOp is one ordered file write/delete operation.
type ReplicationCommitOp struct {
	Path        string `json:"path"`
	SHA         string `json:"sha,omitempty"`
	Size        uint64 `json:"size,omitempty"`
	Overwrite   bool   `json:"overwrite,omitempty"`
	Delete      bool   `json:"delete,omitempty"`
	OperationID string `json:"operationId,omitempty"`
}

// ReplicationFile is one resolved view entry {path, sha256, size}.
type ReplicationFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   uint64 `json:"size"`
}

// ReplicationManifestCommit is one immutable origin-qualified commit entry.
type ReplicationManifestCommit struct {
	Commit       string            `json:"commit"`
	RecordDigest string            `json:"recordDigest"`
	ViewDigest   string            `json:"viewDigest"`
	Record       json.RawMessage   `json:"record"`
	Finished     bool              `json:"finished"`
	Empty        bool              `json:"empty,omitempty"`
	Parent       string            `json:"parent,omitempty"`
	Provenance   []string          `json:"provenance,omitempty"`
	Files        []ReplicationFile `json:"files"`
	CreatedAt    string            `json:"createdAt,omitempty"`
}

// ReplicationRefObservation is a source-signed observed ref head.
type ReplicationRefObservation struct {
	Name          string `json:"name"`
	Head          string `json:"head"`
	ObservationID string `json:"observationId"`
	Sequence      int64  `json:"sequence"`
	PriorHead     string `json:"priorHead,omitempty"`
}

// ReplicationEvidenceItem is one immutable evidence anchor in a manifest.
type ReplicationEvidenceItem struct {
	Kind          string `json:"kind"`
	ID            string `json:"id"`
	Digest        string `json:"digest"`
	Size          int64  `json:"size,omitempty"`
	SchemaVersion int    `json:"schemaVersion,omitempty"`
}

// ReplicationBlobSpec is one immutable blob expected in the content store.
type ReplicationBlobSpec struct {
	SHA256 string `json:"sha256"`
	Size   uint64 `json:"size"`
}

// ReplicationTombstoneTarget identifies the retired origin object.
type ReplicationTombstoneTarget struct {
	Kind   string `json:"kind"` // ref | commit | tag
	Name   string `json:"name,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// ReplicationTombstone is an explicit signed source retirement record.
type ReplicationTombstone struct {
	SchemaVersion        int                        `json:"schemaVersion"`
	TombstoneID          string                     `json:"tombstoneId"`
	OriginInstallationID string                     `json:"originInstallationId"`
	Repo                 string                     `json:"repo"`
	Target               ReplicationTombstoneTarget `json:"target"`
	Reason               string                     `json:"reason"`
	RequestedAt          string                     `json:"requestedAt"`
	Sequence             int64                      `json:"sequence"`
	Signature            ReplicationSignature       `json:"signature"`
	ReceivedAt           string                     `json:"receivedAt,omitempty"`
	ApplyState           string                     `json:"applyState,omitempty"`
}

// ReplicationGap is an explicit structured evidence/closure gap.
type ReplicationGap struct {
	Code    string `json:"code"`
	Subject string `json:"subject,omitempty"`
	Message string `json:"message,omitempty"`
}

// ReplicationManifestLimits summarizes manifest bounds.
type ReplicationManifestLimits struct {
	Bytes    int64 `json:"bytes"`
	Objects  int   `json:"objects"`
	Commits  int   `json:"commits"`
	Evidence int   `json:"evidence"`
}

// ReplicationManifestRepo is one repository slice of a signed manifest.
type ReplicationManifestRepo struct {
	Repo       string                      `json:"repo"`
	Refs       []ReplicationRefObservation `json:"refs"`
	Commits    []ReplicationManifestCommit `json:"commits"`
	Evidence   []ReplicationEvidenceItem   `json:"evidence"`
	Blobs      []ReplicationBlobSpec       `json:"blobs"`
	Tombstones []ReplicationTombstone      `json:"tombstones"`
	Gaps       []ReplicationGap            `json:"gaps,omitempty"`
}

// ReplicationManifest is the immutable signed export manifest.
type ReplicationManifest struct {
	SchemaVersion  int                       `json:"schemaVersion"`
	Protocol       string                    `json:"protocol"`
	ExportID       string                    `json:"exportId"`
	InstallationID string                    `json:"installationId"`
	Sequence       int64                     `json:"sequence"`
	CreatedAt      string                    `json:"createdAt"`
	PinID          string                    `json:"pinId"`
	PinExpiresAt   string                    `json:"pinExpiresAt"`
	Repos          []ReplicationManifestRepo `json:"repos"`
	Gaps           []ReplicationGap          `json:"gaps,omitempty"`
	Limits         ReplicationManifestLimits `json:"limits"`
	Signature      ReplicationSignature      `json:"signature"`
}

// ReplicationPinLease is returned by a bounded pin renewal.
type ReplicationPinLease struct {
	SchemaVersion int    `json:"schemaVersion"`
	PinID         string `json:"pinId"`
	ExportID      string `json:"exportId,omitempty"`
	ExpiresAt     string `json:"expiresAt"`
}

// ReplicationCursorRepo is the durable per-repo destination cursor.
type ReplicationCursorRepo struct {
	LastSequence          int64  `json:"lastSequence"`
	LastManifestDigest    string `json:"lastManifestDigest,omitempty"`
	LastSuccessfulAt      string `json:"lastSuccessfulAt,omitempty"`
	LastAttemptAt         string `json:"lastAttemptAt,omitempty"`
	LastVerifiedBlobCount int    `json:"lastVerifiedBlobCount,omitempty"`
	LastErrorCode         string `json:"lastErrorCode,omitempty"`
	LastError             string `json:"lastError,omitempty"`
}

// ReplicationCursor is the durable per-link cursor state.
type ReplicationCursor struct {
	SchemaVersion      int                              `json:"schemaVersion"`
	LinkID             string                           `json:"linkId"`
	PeerInstallationID string                           `json:"peerInstallationId"`
	Repos              map[string]ReplicationCursorRepo `json:"repos"`
}

// ReplicationRevision is one immutable origin-qualified replica revision.
type ReplicationRevision struct {
	SchemaVersion        int                       `json:"schemaVersion"`
	OriginInstallationID string                    `json:"originInstallationId"`
	Repo                 string                    `json:"repo"`
	Replica              string                    `json:"replica,omitempty"`
	Commit               string                    `json:"commit"`
	RecordDigest         string                    `json:"recordDigest"`
	ViewDigest           string                    `json:"viewDigest"`
	Record               ReplicationCommitRecord   `json:"record"`
	Files                []ReplicationFile         `json:"files"`
	Status               string                    `json:"status"` // verified | incomplete
	Complete             bool                      `json:"complete"`
	Gaps                 []ReplicationGap          `json:"gaps,omitempty"`
	Evidence             []ReplicationEvidenceItem `json:"evidence,omitempty"`
	ExportID             string                    `json:"exportId,omitempty"`
	Sequence             int64                     `json:"sequence,omitempty"`
	AppliedAt            string                    `json:"appliedAt,omitempty"`
	Tombstoned           bool                      `json:"tombstoned,omitempty"`
}

// ReplicationRefState is the destination replica ref observation state.
type ReplicationRefState struct {
	SchemaVersion        int    `json:"schemaVersion"`
	OriginInstallationID string `json:"originInstallationId"`
	Repo                 string `json:"repo"`
	Replica              string `json:"replica,omitempty"`
	Ref                  string `json:"ref"`
	Head                 string `json:"head,omitempty"`
	PriorHead            string `json:"priorHead,omitempty"`
	Sequence             int64  `json:"sequence,omitempty"`
	ObservationID        string `json:"observationId,omitempty"`
	Status               string `json:"status"` // observed | current | diverged | rewind_disallowed | tombstoned
	Detail               string `json:"detail,omitempty"`
	FollowBranch         bool   `json:"followBranch,omitempty"`
	UpdatedAt            string `json:"updatedAt,omitempty"`
}

// ReplicationEvidenceEnvelope is immutable replicated evidence metadata.
type ReplicationEvidenceEnvelope struct {
	SchemaVersion         int              `json:"schemaVersion"`
	OriginInstallationID  string           `json:"originInstallationId"`
	Kind                  string           `json:"kind"`
	ID                    string           `json:"id"`
	Digest                string           `json:"digest"`
	Size                  int64            `json:"size"`
	DeclaredSchemaVersion int              `json:"declaredSchemaVersion,omitempty"`
	State                 string           `json:"state"` // verified | unverified
	Gaps                  []ReplicationGap `json:"gaps,omitempty"`
	StoredAt              string           `json:"storedAt,omitempty"`
}

// ReplicationImportSource is the origin-qualified materialization source.
type ReplicationImportSource struct {
	OriginInstallationID string `json:"originInstallationId"`
	Repo                 string `json:"repo"`
	Commit               string `json:"commit"`
	RecordDigest         string `json:"recordDigest"`
	ViewDigest           string `json:"viewDigest"`
}

// ReplicationEvidenceState summarizes evidence for materialization.
type ReplicationEvidenceState struct {
	Complete                bool             `json:"complete"`
	Gaps                    []ReplicationGap `json:"gaps,omitempty"`
	AcceptSourceAssessments bool             `json:"acceptSourceAssessments"`
}

// ReplicationValidationState records local validation policy outcome.
type ReplicationValidationState struct {
	Policy             string `json:"policy"`
	Outcome            string `json:"outcome"`
	ProductionEligible bool   `json:"productionEligible"`
}

// ReplicationImport is the immutable materialization provenance sidecar.
type ReplicationImport struct {
	SchemaVersion int                        `json:"schemaVersion"`
	ImportID      string                     `json:"importId"`
	LocalCommit   string                     `json:"localCommit"`
	LocalRepo     string                     `json:"localRepo"`
	LocalBranch   string                     `json:"localBranch"`
	Source        ReplicationImportSource    `json:"source"`
	EvidenceState ReplicationEvidenceState   `json:"evidenceState"`
	Validation    ReplicationValidationState `json:"validation"`
	RequestHash   string                     `json:"requestHash,omitempty"`
	CreatedAt     string                     `json:"createdAt,omitempty"`
	Replayed      bool                       `json:"replayed,omitempty"`
}

// ReplicationMaterializeRequest requests explicit local materialization.
type ReplicationMaterializeRequest struct {
	SchemaVersion        int    `json:"schemaVersion,omitempty"`
	LinkID               string `json:"linkId"`
	SourceRepo           string `json:"sourceRepo"`
	Commit               string `json:"commit"`
	TargetRepo           string `json:"targetRepo"`
	TargetBranch         string `json:"targetBranch"`
	IdempotencyKey       string `json:"idempotencyKey"`
	ExpectedTargetHead   string `json:"expectedTargetHead,omitempty"`
	OriginInstallationID string `json:"originInstallationId,omitempty"`
}

// ReplicationRefResetRequest explicitly resets a replica ref with CAS.
type ReplicationRefResetRequest struct {
	SourceRepo     string `json:"sourceRepo"`
	Ref            string `json:"ref"`
	ExpectedHead   string `json:"expectedHead"`
	Head           string `json:"head"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// ReplicationDivergence reports a ref/observation conflict.
type ReplicationDivergence struct {
	Ref      string `json:"ref"`
	Code     string `json:"code"`
	Expected string `json:"expected,omitempty"`
	Observed string `json:"observed,omitempty"`
	Message  string `json:"message,omitempty"`
}

// ReplicationSyncRepoResult summarizes one replicated repository.
type ReplicationSyncRepoResult struct {
	SourceRepo     string                  `json:"sourceRepo"`
	Replica        string                  `json:"replica"`
	ExportID       string                  `json:"exportId,omitempty"`
	Sequence       int64                   `json:"sequence,omitempty"`
	ManifestDigest string                  `json:"manifestDigest,omitempty"`
	CursorAdvanced bool                    `json:"cursorAdvanced"`
	CommitsApplied int                     `json:"commitsApplied"`
	BlobsFetched   int                     `json:"blobsFetched"`
	BlobsReused    int                     `json:"blobsReused"`
	BytesFetched   int64                   `json:"bytesFetched"`
	EvidenceCount  int                     `json:"evidenceCount"`
	RefsObserved   []string                `json:"refsObserved,omitempty"`
	RefsMirrored   []string                `json:"refsMirrored,omitempty"`
	Divergences    []ReplicationDivergence `json:"divergences,omitempty"`
	Tombstones     []string                `json:"tombstones,omitempty"`
	Gaps           []ReplicationGap        `json:"gaps,omitempty"`
	Status         string                  `json:"status"`
	Replayed       bool                    `json:"replayed,omitempty"`
	Stale          bool                    `json:"stale,omitempty"`
}

// ReplicationSyncResult is returned by a link sync.
type ReplicationSyncResult struct {
	SchemaVersion int                         `json:"schemaVersion"`
	LinkID        string                      `json:"linkId"`
	Replayed      bool                        `json:"replayed,omitempty"`
	Repos         []ReplicationSyncRepoResult `json:"repos"`
}

// ReplicationCursorStatus is the operator-facing cursor summary.
type ReplicationCursorStatus struct {
	SourceRepo            string `json:"sourceRepo"`
	Replica               string `json:"replica"`
	LastSequence          int64  `json:"lastSequence"`
	LastManifestDigest    string `json:"lastManifestDigest,omitempty"`
	LastSuccessfulAt      string `json:"lastSuccessfulAt,omitempty"`
	LastAttemptAt         string `json:"lastAttemptAt,omitempty"`
	LastVerifiedBlobCount int    `json:"lastVerifiedBlobCount,omitempty"`
	LastErrorCode         string `json:"lastErrorCode,omitempty"`
	LastError             string `json:"lastError,omitempty"`
}

// ReplicationLinkStatus is the bounded operator status for one link.
type ReplicationLinkStatus struct {
	SchemaVersion int                       `json:"schemaVersion"`
	Link          ReplicationLink           `json:"link"`
	Peer          ReplicationPeer           `json:"peer"`
	Cursors       []ReplicationCursorStatus `json:"cursors"`
	Refs          []ReplicationRefState     `json:"refs"`
	Tombstones    []ReplicationTombstone    `json:"tombstones,omitempty"`
	Revisions     int                       `json:"revisions"`
	StoredBytes   int64                     `json:"storedBytes"`
	LastErrorCode string                    `json:"lastErrorCode,omitempty"`
	LastError     string                    `json:"lastError,omitempty"`
}

// ReplicationOverview is the aggregate local management status.
type ReplicationOverview struct {
	SchemaVersion int                     `json:"schemaVersion"`
	Installation  ReplicationInstallation `json:"installation"`
	Peers         []ReplicationPeer       `json:"peers"`
	Links         []ReplicationLink       `json:"links"`
	Grants        []ReplicationGrant      `json:"grants,omitempty"`
	Revisions     int                     `json:"revisions"`
	Imports       int                     `json:"imports"`
	StoredBytes   int64                   `json:"storedBytes"`
}

// ReplicationCreateExportRequest is the raw manifest request/response
// convenience wrapper used by client helpers.
type ReplicationCreateExportRequest = ReplicationExportRequest

// ---- client methods ----

// ReplicationInstallation returns the local public installation record.
func (c *Client) ReplicationInstallation() (ReplicationInstallation, error) {
	var out ReplicationInstallation
	err := c.do("GET", "/api/v1/replication/installation", nil, &out)
	return out, err
}

// ReplicationStatus returns the aggregate replication management status.
func (c *Client) ReplicationStatus() (ReplicationOverview, error) {
	var out ReplicationOverview
	err := c.do("GET", "/api/v1/replication/status", nil, &out)
	return out, err
}

// EnrollReplicationPeer enrolls a pinned source peer out of band.
func (c *Client) EnrollReplicationPeer(peer ReplicationPeer) (ReplicationPeer, error) {
	if peer.SchemaVersion == 0 {
		peer.SchemaVersion = ReplicationSchemaVersion
	}
	var out ReplicationPeer
	err := c.do("POST", "/api/v1/replication/peers", peer, &out)
	return out, err
}

// ListReplicationPeers lists enrolled peers.
func (c *Client) ListReplicationPeers() ([]ReplicationPeer, error) {
	var out []ReplicationPeer
	err := c.do("GET", "/api/v1/replication/peers", nil, &out)
	return out, err
}

// GetReplicationPeer inspects one enrolled peer.
func (c *Client) GetReplicationPeer(id string) (ReplicationPeer, error) {
	var out ReplicationPeer
	err := c.do("GET", "/api/v1/replication/peers/"+url.PathEscape(id), nil, &out)
	return out, err
}

// RevokeReplicationPeer revokes a peer and its pinned keys.
func (c *Client) RevokeReplicationPeer(id string) (ReplicationPeer, error) {
	var out ReplicationPeer
	err := c.do("POST", "/api/v1/replication/peers/"+url.PathEscape(id)+"/revoke", nil, &out)
	return out, err
}

// CreateReplicationGrant creates a scoped source-side read grant.
func (c *Client) CreateReplicationGrant(req ReplicationGrantRequest) (ReplicationGrant, error) {
	if req.SchemaVersion == 0 {
		req.SchemaVersion = ReplicationSchemaVersion
	}
	var out ReplicationGrant
	err := c.do("POST", "/api/v1/replication/grants", req, &out)
	return out, err
}

// ListReplicationGrants lists source-side grants (public metadata only).
func (c *Client) ListReplicationGrants() ([]ReplicationGrant, error) {
	var out []ReplicationGrant
	err := c.do("GET", "/api/v1/replication/grants", nil, &out)
	return out, err
}

// DeleteReplicationGrant revokes and removes a source-side grant.
func (c *Client) DeleteReplicationGrant(id string) error {
	return c.do("DELETE", "/api/v1/replication/grants/"+url.PathEscape(id), nil, nil)
}

// CreateReplicationLink creates a destination pull link.
func (c *Client) CreateReplicationLink(link ReplicationLink) (ReplicationLink, error) {
	if link.SchemaVersion == 0 {
		link.SchemaVersion = ReplicationSchemaVersion
	}
	var out ReplicationLink
	err := c.do("POST", "/api/v1/replication/links", link, &out)
	return out, err
}

// ListReplicationLinks lists destination links.
func (c *Client) ListReplicationLinks() ([]ReplicationLink, error) {
	var out []ReplicationLink
	err := c.do("GET", "/api/v1/replication/links", nil, &out)
	return out, err
}

// GetReplicationLink inspects one link.
func (c *Client) GetReplicationLink(id string) (ReplicationLink, error) {
	var out ReplicationLink
	err := c.do("GET", "/api/v1/replication/links/"+url.PathEscape(id), nil, &out)
	return out, err
}

// SetReplicationLinkEnabled enables or disables a link.
func (c *Client) SetReplicationLinkEnabled(id string, enabled bool) (ReplicationLink, error) {
	action := "disable"
	if enabled {
		action = "enable"
	}
	var out ReplicationLink
	err := c.do("POST", "/api/v1/replication/links/"+url.PathEscape(id)+"/"+action, nil, &out)
	return out, err
}

// SyncReplicationLink triggers one bounded pull sync.
func (c *Client) SyncReplicationLink(id string) (ReplicationSyncResult, error) {
	var out ReplicationSyncResult
	err := c.do("POST", "/api/v1/replication/links/"+url.PathEscape(id)+"/sync", nil, &out)
	return out, err
}

// ReplicationLinkStatus returns link cursor/divergence/tombstone status.
func (c *Client) ReplicationLinkStatus(id string) (ReplicationLinkStatus, error) {
	var out ReplicationLinkStatus
	err := c.do("GET", "/api/v1/replication/links/"+url.PathEscape(id)+"/status", nil, &out)
	return out, err
}

// ResetReplicationRef explicitly CAS-resets a replica ref observation.
func (c *Client) ResetReplicationRef(linkID string, req ReplicationRefResetRequest) (ReplicationRefState, error) {
	var out ReplicationRefState
	err := c.do("POST", "/api/v1/replication/links/"+url.PathEscape(linkID)+"/refs/reset", req, &out)
	return out, err
}

// MaterializeReplication explicitly materializes a verified replica revision
// as a new local commit with a replication provenance sidecar.
func (c *Client) MaterializeReplication(linkID string, req ReplicationMaterializeRequest) (ReplicationImport, error) {
	if req.SchemaVersion == 0 {
		req.SchemaVersion = ReplicationSchemaVersion
	}
	req.LinkID = linkID
	var out ReplicationImport
	err := c.do("POST", "/api/v1/replication/links/"+url.PathEscape(linkID)+"/materialize", req, &out)
	return out, err
}

// GetReplicationRevision reads one verified replica revision record.
func (c *Client) GetReplicationRevision(origin, repo, commit string) (ReplicationRevision, error) {
	p := "/api/v1/replication/revisions/" + url.PathEscape(origin) + "/" + url.PathEscape(repo) + "/" + url.PathEscape(commit)
	var out ReplicationRevision
	err := c.do("GET", p, nil, &out)
	return out, err
}

// ListReplicationRevisions lists replica revisions for one origin repo.
func (c *Client) ListReplicationRevisions(origin, repo string) ([]ReplicationRevision, error) {
	p := "/api/v1/replication/revisions/" + url.PathEscape(origin) + "/" + url.PathEscape(repo)
	var out []ReplicationRevision
	err := c.do("GET", p, nil, &out)
	return out, err
}

// GetReplicationImport inspects one materialization sidecar.
func (c *Client) GetReplicationImport(id string) (ReplicationImport, error) {
	var out ReplicationImport
	err := c.do("GET", "/api/v1/replication/imports/"+url.PathEscape(id), nil, &out)
	return out, err
}

// CreateReplicationTombstone creates a signed source-side retirement record.
func (c *Client) CreateReplicationTombstone(t ReplicationTombstone) (ReplicationTombstone, error) {
	var out ReplicationTombstone
	err := c.do("POST", "/api/v1/replication/tombstones", t, &out)
	return out, err
}

// ListReplicationTombstones lists local tombstones (source- or destination-side).
func (c *Client) ListReplicationTombstones() ([]ReplicationTombstone, error) {
	var out []ReplicationTombstone
	err := c.do("GET", "/api/v1/replication/tombstones", nil, &out)
	return out, err
}

// ParseReplicationRevisionArg parses an origin-qualified remote reference
// `replica:<origin>/<repo>@<commitId>`. It rejects bare local-looking refs
// and validates the origin-qualified shape.
func ParseReplicationRevisionArg(raw string) (origin, repo, commit string, err error) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "replica:") {
		return "", "", "", fmt.Errorf("replica revision must use replica:<origin>/<repo>@<commitId>")
	}
	s = strings.TrimPrefix(s, "replica:")
	at := strings.LastIndexByte(s, '@')
	if at <= 0 || at == len(s)-1 {
		return "", "", "", fmt.Errorf("replica revision must be replica:<origin>/<repo>@<commitId>")
	}
	left, commit := s[:at], s[at+1:]
	slash := strings.IndexByte(left, '/')
	if slash <= 0 || slash == len(left)-1 || strings.Contains(left[slash+1:], "/") {
		return "", "", "", fmt.Errorf("replica revision must be replica:<origin>/<repo>@<commitId>")
	}
	origin = left[:slash]
	repo = left[slash+1:]
	if len(commit) != 16 {
		return "", "", "", fmt.Errorf("replica commit id must be 16 lowercase hex characters")
	}
	for _, r := range commit {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return "", "", "", fmt.Errorf("replica commit id must be 16 lowercase hex characters")
		}
	}
	return origin, repo, commit, nil
}

// FormatReplicationRevisionArg renders the explicit origin-qualified ref.
func FormatReplicationRevisionArg(origin, repo, commit string) string {
	return "replica:" + origin + "/" + repo + "@" + commit
}

// ReplicationStatusText renders a stable compact human summary for CLI use.
func ReplicationStatusText(o ReplicationOverview) string {
	var b strings.Builder
	fmt.Fprintf(&b, "installation %s\n", o.Installation.InstallationID)
	fmt.Fprintf(&b, "peers %d links %d revisions %d imports %d storedBytes %d\n",
		len(o.Peers), len(o.Links), o.Revisions, o.Imports, o.StoredBytes)
	return b.String()
}
