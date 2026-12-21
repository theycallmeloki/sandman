package connectors

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Durable PostgreSQL checkpoint codec.
//
// The committed checkpoint is provider-tagged and schema-versioned so a
// checkpoint written by another source adapter (or a newer daemon) is refused
// with checkpoint_incompatible instead of being reinterpreted. Cursor tuples
// are stored as typed canonical values and are never interpolated into SQL;
// schema fingerprints bind a checkpoint to the inspected result schema so a
// source schema change blocks with schema_changed until explicitly reconciled.

const (
	// PostgresCheckpointSchemaVersion is the current PostgreSQL
	// source-checkpoint codec version.
	PostgresCheckpointSchemaVersion = 1
)

// PostgresCheckpoint is the provider-tagged durable checkpoint stored in a
// connector checkpoint's SourceCheckpoint map. Secret values never appear
// here; it carries only extraction mode, schema fingerprint, the last
// committed typed cursor tuple, the committed manifest digest, and a row
// count.
type PostgresCheckpoint struct {
	SchemaVersion           int
	Provider                string
	Mode                    string // cursor | full
	SchemaFingerprint       string
	CursorColumns           []string
	CursorValues            []PostgresValue
	CommittedManifestDigest string
	RowCount                int64
}

func postgresCheckpointError(message string) *AdapterError {
	return &AdapterError{Code: "checkpoint_incompatible", Message: message, Retryable: false}
}

func validatePostgresCursorColumns(cols []string) error {
	if len(cols) == 0 {
		return postgresCheckpointError("PostgreSQL checkpoint cursor columns are empty")
	}
	if len(cols) > maxPostgresOrderByCols {
		return postgresCheckpointError(fmt.Sprintf("PostgreSQL checkpoint cursor has %d columns; the limit is %d", len(cols), maxPostgresOrderByCols))
	}
	seen := map[string]bool{}
	for i, col := range cols {
		if !identifierRE.MatchString(col) {
			return postgresCheckpointError(fmt.Sprintf("PostgreSQL checkpoint cursor column %d is invalid", i))
		}
		key := strings.ToLower(col)
		if seen[key] {
			return postgresCheckpointError(fmt.Sprintf("PostgreSQL checkpoint cursor column %q is duplicated", col))
		}
		seen[key] = true
	}
	return nil
}

func validatePostgresCursorValues(values []PostgresValue) error {
	if len(values) == 0 {
		return postgresCheckpointError("PostgreSQL checkpoint cursor values are empty")
	}
	for i, v := range values {
		if err := ValidatePostgresValue(v); err != nil {
			return postgresCheckpointError(fmt.Sprintf("PostgreSQL checkpoint cursor value %d is invalid: %v", i, err))
		}
	}
	return nil
}

// EncodePostgresCheckpoint encodes a checkpoint into the flat typed string map
// carried by Checkpoint.SourceCheckpoint.
func EncodePostgresCheckpoint(cp PostgresCheckpoint) (map[string]string, error) {
	if cp.Provider == "" {
		cp.Provider = postgresProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = PostgresCheckpointSchemaVersion
	}
	if cp.Provider != postgresProviderName {
		return nil, postgresCheckpointError(fmt.Sprintf("checkpoint provider %q does not match source type %q", cp.Provider, postgresProviderName))
	}
	if cp.SchemaVersion != PostgresCheckpointSchemaVersion {
		return nil, postgresCheckpointError(fmt.Sprintf("unsupported PostgreSQL checkpoint schema version %d", cp.SchemaVersion))
	}
	if cp.Mode != "cursor" && cp.Mode != "full" {
		return nil, postgresCheckpointError(fmt.Sprintf("invalid PostgreSQL checkpoint extraction mode %q", cp.Mode))
	}
	fingerprint := strings.TrimSpace(cp.SchemaFingerprint)
	if !isSHA256Hex(fingerprint) {
		return nil, postgresCheckpointError("PostgreSQL checkpoint schema fingerprint is missing or invalid")
	}
	fingerprint = strings.ToLower(fingerprint)
	digest := strings.TrimSpace(cp.CommittedManifestDigest)
	if !isSHA256Hex(digest) {
		return nil, postgresCheckpointError("PostgreSQL checkpoint manifest digest is missing or invalid")
	}
	digest = strings.ToLower(digest)
	if cp.RowCount < 0 {
		return nil, postgresCheckpointError("PostgreSQL checkpoint row count must be non-negative")
	}
	if len(cp.CursorColumns) != len(cp.CursorValues) {
		return nil, postgresCheckpointError("PostgreSQL checkpoint cursor columns and values must have the same length")
	}
	if len(cp.CursorColumns) > 0 {
		if err := validatePostgresCursorColumns(cp.CursorColumns); err != nil {
			return nil, err
		}
		if err := validatePostgresCursorValues(cp.CursorValues); err != nil {
			return nil, err
		}
	}
	if cp.Mode == "full" && len(cp.CursorColumns) > 0 {
		return nil, postgresCheckpointError("PostgreSQL full-extraction checkpoint must not carry a cursor tuple")
	}
	raw := map[string]string{
		"provider":                postgresProviderName,
		"schemaVersion":           strconv.Itoa(PostgresCheckpointSchemaVersion),
		"mode":                    cp.Mode,
		"schemaFingerprint":       fingerprint,
		"committedManifestDigest": digest,
		"rowCount":                strconv.FormatInt(cp.RowCount, 10),
	}
	if len(cp.CursorColumns) > 0 {
		colsJSON, err := json.Marshal(cp.CursorColumns)
		if err != nil {
			return nil, postgresCheckpointError("cannot encode PostgreSQL checkpoint cursor columns")
		}
		valuesJSON, err := json.Marshal(cp.CursorValues)
		if err != nil {
			return nil, postgresCheckpointError("cannot encode PostgreSQL checkpoint cursor values")
		}
		raw["cursorColumns"] = string(colsJSON)
		raw["cursorValues"] = string(valuesJSON)
	}
	return raw, nil
}

// DecodePostgresCheckpoint decodes and validates a provider-tagged PostgreSQL
// checkpoint. Unknown providers, corrupt values, invalid cursor tuples, and
// newer schema versions are refused with checkpoint_incompatible.
func DecodePostgresCheckpoint(raw map[string]string) (PostgresCheckpoint, error) {
	if len(raw) == 0 {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL source checkpoint is missing")
	}
	provider := strings.TrimSpace(raw["provider"])
	if provider == "" {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint is not provider-tagged")
	}
	if provider != postgresProviderName {
		return PostgresCheckpoint{}, postgresCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not postgres", provider))
	}
	verStr := strings.TrimSpace(raw["schemaVersion"])
	if verStr == "" {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint schema version is missing")
	}
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver <= 0 {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint schema version is invalid")
	}
	if ver > PostgresCheckpointSchemaVersion {
		return PostgresCheckpoint{}, postgresCheckpointError(fmt.Sprintf("PostgreSQL checkpoint schema version %d is newer than supported %d", ver, PostgresCheckpointSchemaVersion))
	}
	if ver != PostgresCheckpointSchemaVersion {
		return PostgresCheckpoint{}, postgresCheckpointError(fmt.Sprintf("unsupported PostgreSQL checkpoint schema version %d", ver))
	}
	mode := strings.TrimSpace(raw["mode"])
	if mode != "cursor" && mode != "full" {
		return PostgresCheckpoint{}, postgresCheckpointError(fmt.Sprintf("invalid PostgreSQL checkpoint extraction mode %q", mode))
	}
	fingerprint := strings.TrimSpace(raw["schemaFingerprint"])
	if !isSHA256Hex(fingerprint) {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint schema fingerprint is missing or invalid")
	}
	digest := strings.TrimSpace(raw["committedManifestDigest"])
	if !isSHA256Hex(digest) {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint manifest digest is missing or invalid")
	}
	cp := PostgresCheckpoint{
		SchemaVersion:           ver,
		Provider:                provider,
		Mode:                    mode,
		SchemaFingerprint:       strings.ToLower(fingerprint),
		CommittedManifestDigest: strings.ToLower(digest),
	}
	if v, ok := raw["rowCount"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint row count is invalid")
		}
		cp.RowCount = n
	}
	colsRaw := strings.TrimSpace(raw["cursorColumns"])
	valsRaw := strings.TrimSpace(raw["cursorValues"])
	if colsRaw == "" && valsRaw == "" {
		if mode == "cursor" {
			// No cursor yet is valid for a checkpoint written before the first
			// committed batch, but a full checkpoint never carries a cursor.
			return cp, nil
		}
		return cp, nil
	}
	if mode == "full" {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL full-extraction checkpoint must not carry a cursor tuple")
	}
	if colsRaw == "" || valsRaw == "" {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint cursor columns and values must both be present")
	}
	if err := json.Unmarshal([]byte(colsRaw), &cp.CursorColumns); err != nil {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint cursor columns are corrupt")
	}
	if err := validatePostgresCursorColumns(cp.CursorColumns); err != nil {
		return PostgresCheckpoint{}, err
	}
	if err := json.Unmarshal([]byte(valsRaw), &cp.CursorValues); err != nil {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint cursor values are corrupt")
	}
	if err := validatePostgresCursorValues(cp.CursorValues); err != nil {
		return PostgresCheckpoint{}, err
	}
	if len(cp.CursorColumns) != len(cp.CursorValues) {
		return PostgresCheckpoint{}, postgresCheckpointError("PostgreSQL checkpoint cursor columns and values must have the same length")
	}
	return cp, nil
}

// PostgresCheckpointFromConnectorCheckpoint decodes the PostgreSQL checkpoint
// from a connector's prior checkpoint (nil when the connector has no prior
// checkpoint).
func PostgresCheckpointFromConnectorCheckpoint(cp *Checkpoint) (*PostgresCheckpoint, error) {
	if cp == nil {
		return nil, nil
	}
	if len(cp.SourceCheckpoint) == 0 {
		return nil, postgresCheckpointError("connector checkpoint has no PostgreSQL source checkpoint")
	}
	pgcp, err := DecodePostgresCheckpoint(cp.SourceCheckpoint)
	if err != nil {
		return nil, err
	}
	return &pgcp, nil
}

// ValidateForConfig verifies that a checkpoint belongs to the current source
// extraction mode and cursor column configuration. A mismatch requires an
// explicit checkpoint reset.
func (cp PostgresCheckpoint) ValidateForConfig(cfg PostgresConfig) error {
	normalized, err := normalizePostgresConfig(cfg)
	if err != nil {
		return err
	}
	if _, err := EncodePostgresCheckpoint(cp); err != nil {
		return err
	}
	if cp.Mode != normalized.Extraction.Mode {
		return postgresCheckpointError("PostgreSQL checkpoint extraction mode does not match the current connector; reset the checkpoint to continue")
	}
	if cp.Mode == "cursor" && len(cp.CursorColumns) > 0 {
		if len(cp.CursorColumns) != len(normalized.Extraction.OrderBy) {
			return postgresCheckpointError("PostgreSQL checkpoint cursor columns do not match source.extraction.orderBy")
		}
		for i := range cp.CursorColumns {
			if cp.CursorColumns[i] != normalized.Extraction.OrderBy[i] {
				return postgresCheckpointError("PostgreSQL checkpoint cursor columns do not match source.extraction.orderBy")
			}
		}
	}
	return nil
}

// ValidateForSchema compares the checkpoint schema fingerprint with the
// currently inspected result schema. A changed fingerprint blocks the run with
// schema_changed and never silently reinterprets old cursor values.
func (cp PostgresCheckpoint) ValidateForSchema(schema PostgresSchema) error {
	if _, err := EncodePostgresCheckpoint(cp); err != nil {
		return err
	}
	fingerprint, err := schema.Fingerprint()
	if err != nil {
		return &AdapterError{Code: "schema_changed", Message: "PostgreSQL result schema is invalid: " + err.Error(), Retryable: false}
	}
	if !strings.EqualFold(cp.SchemaFingerprint, fingerprint) {
		return &AdapterError{Code: "schema_changed", Message: "PostgreSQL result schema changed since the committed checkpoint; update or reset the connector to continue", Retryable: false}
	}
	return nil
}

// CursorParams returns a copy of the typed cursor tuple values, ready to bind
// as parameterized keyset query parameters.
func (cp PostgresCheckpoint) CursorParams() []PostgresValue {
	if len(cp.CursorValues) == 0 {
		return nil
	}
	out := make([]PostgresValue, len(cp.CursorValues))
	copy(out, cp.CursorValues)
	return out
}
