package replication

import (
	"fmt"
	"net/http"
)

// Error is a replication control-plane error carrying a stable machine code
// and HTTP status. Messages name safe identities/digests/scopes/bounds only:
// never tokens, secret values, raw peer bodies, or host paths.
type Error struct {
	Code    string
	Message string
	Status  int
}

func (e *Error) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

func (e *Error) ErrorCode() string { return e.Code }

func (e *Error) HTTPStatus() int {
	if e.Status != 0 {
		return e.Status
	}
	switch e.Code {
	case CodeUnauthenticated:
		return http.StatusUnauthorized
	case CodeForbidden, CodeTokenRevoked, CodePeerRevoked:
		return http.StatusForbidden
	case CodeNotFound, CodeRepoNotFound:
		return http.StatusNotFound
	case CodeIdentityConflict, CodeCursorConflict, CodeMappingConflict, CodeIdempotencyConflict,
		CodeDiverged, CodeRewindDisallowed, CodeMaterializationConflict,
		CodeEvidenceIncomplete, CodePinExpired:
		return http.StatusConflict
	case CodeQuotaExceeded, CodeBoundsExceeded:
		return http.StatusRequestEntityTooLarge
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeProtocolUnsupported, CodeSchemaUnsupported:
		return http.StatusUpgradeRequired
	case CodeSourceUnreachable, CodeSourceTimeout:
		return http.StatusBadGateway
	case CodeDiskPressure:
		return http.StatusServiceUnavailable
	}
	return http.StatusBadRequest
}

// Stable replication failure codes (docs/guides/dataset-replication.md).
const (
	CodeInvalidRequest          = "replication_invalid_request"
	CodeUnauthenticated         = "replication_unauthenticated"
	CodeForbidden               = "replication_forbidden"
	CodeTokenExpired            = "replication_token_expired"
	CodeTokenRevoked            = "replication_token_revoked"
	CodePeerUnknown             = "replication_peer_unknown"
	CodePeerRevoked             = "replication_peer_revoked"
	CodeKeyMismatch             = "replication_key_mismatch"
	CodeSignatureInvalid        = "replication_signature_invalid"
	CodeIdentityConflict        = "replication_identity_conflict"
	CodeProtocolUnsupported     = "replication_protocol_unsupported"
	CodeSchemaUnsupported       = "replication_schema_unsupported"
	CodeManifestInvalid         = "replication_manifest_invalid"
	CodePathInvalid             = "replication_path_invalid"
	CodeNotFound                = "replication_not_found"
	CodeRepoNotFound            = "replication_repo_not_found"
	CodeSourceUnreachable       = "replication_source_unreachable"
	CodeSourceTimeout           = "replication_source_timeout"
	CodeRateLimited             = "replication_rate_limited"
	CodeDigestMismatch          = "replication_digest_mismatch"
	CodeSizeMismatch            = "replication_size_mismatch"
	CodePinExpired              = "replication_pin_expired"
	CodePartial                 = "replication_partial"
	CodeCursorConflict          = "replication_cursor_conflict"
	CodeDiverged                = "replica_diverged"
	CodeRewindDisallowed        = "replication_source_rewind_disallowed"
	CodeMappingConflict         = "replication_mapping_conflict"
	CodeIdempotencyConflict     = "replication_idempotency_conflict"
	CodeQuotaExceeded           = "replication_quota_exceeded"
	CodeBoundsExceeded          = "bounds_exceeded"
	CodeDiskPressure            = "replication_disk_pressure"
	CodeEvidenceIncomplete      = "replication_evidence_incomplete"
	CodeMaterializationConflict = "replication_materialization_conflict"
	CodeLinkDisabled            = "replication_link_disabled"
	CodeSecretUnavailable       = "replication_secret_unavailable"
	CodeTombstoneConflict       = "replication_tombstone_conflict"
)

func errCode(code string, status int, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Status: status}
}

func errInvalid(format string, args ...any) error {
	return &Error{Code: CodeInvalidRequest, Message: fmt.Sprintf(format, args...), Status: http.StatusBadRequest}
}

func errNotFound(format string, args ...any) error {
	return &Error{Code: CodeNotFound, Message: fmt.Sprintf(format, args...), Status: http.StatusNotFound}
}
