package connectors

// PostgreSQL typed values and result schema helpers: canonical types, OID
// mapping, and deterministic schema canonicalization/fingerprinting.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// ---- typed values and schema ----

// PostgresValueType is the canonical typed representation used for query
// results, parameters, and durable checkpoint cursor tuples.
type PostgresValueType string

const (
	PostgresTypeNull      PostgresValueType = "null"
	PostgresTypeBoolean   PostgresValueType = "boolean"
	PostgresTypeNumber    PostgresValueType = "number"
	PostgresTypeTimestamp PostgresValueType = "timestamp"
	PostgresTypeDate      PostgresValueType = "date"
	PostgresTypeText      PostgresValueType = "text"
	PostgresTypeBytes     PostgresValueType = "bytes"
)

// PostgresValue is one typed canonical source value. Values are never
// interpolated into SQL; parameters and checkpoint tuples are bound through
// the protocol.
type PostgresValue struct {
	Type  PostgresValueType `json:"type"`
	Value string            `json:"value"`
}

// PostgresNullValue returns the typed NULL value.
func PostgresNullValue() PostgresValue {
	return PostgresValue{Type: PostgresTypeNull}
}

// IsNull reports whether the value is SQL NULL.
func (v PostgresValue) IsNull() bool { return v.Type == PostgresTypeNull }

// PostgresColumn is one result-set column from RowDescription.
type PostgresColumn struct {
	Ordinal      int    `json:"ordinal"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	TypeOID      uint32 `json:"typeOid"`
	TypeSize     int16  `json:"typeSize"`
	TypeModifier int32  `json:"typeModifier"`
}

// PostgresSchema is the canonical result schema inspected before extraction.
type PostgresSchema struct {
	Columns []PostgresColumn `json:"columns"`
}

type postgresSchemaCanonical struct {
	SchemaVersion int              `json:"schemaVersion"`
	Provider      string           `json:"provider"`
	Columns       []PostgresColumn `json:"columns"`
}

// PostgresSchemaVersion is the current canonical schema document version.
const PostgresSchemaVersion = 1

// CanonicalBytes returns deterministic canonical JSON for the inspected
// schema. Columns must have sequential ordinals and non-empty names/types.
func (s PostgresSchema) CanonicalBytes() ([]byte, error) {
	if len(s.Columns) == 0 {
		return nil, fmt.Errorf("PostgreSQL schema has no columns")
	}
	cols := make([]PostgresColumn, len(s.Columns))
	copy(cols, s.Columns)
	for i := range cols {
		c := cols[i]
		if c.Ordinal != i+1 {
			return nil, fmt.Errorf("PostgreSQL schema column ordinal %d is out of sequence", c.Ordinal)
		}
		if c.Name == "" || !utf8.ValidString(c.Name) {
			return nil, fmt.Errorf("PostgreSQL schema column %d has an invalid name", i+1)
		}
		if c.Type == "" || !utf8.ValidString(c.Type) {
			return nil, fmt.Errorf("PostgreSQL schema column %q has an invalid type", c.Name)
		}
		// Duplicate result column names are legal SQL and remain distinct in
		// the canonical document through their ordinals.
	}
	doc := postgresSchemaCanonical{
		SchemaVersion: PostgresSchemaVersion,
		Provider:      postgresProviderName,
		Columns:       cols,
	}
	return json.Marshal(doc)
}

// Fingerprint returns the lowercase hex SHA-256 of the canonical schema.
func (s PostgresSchema) Fingerprint() (string, error) {
	b, err := s.CanonicalBytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

var postgresTypeTable = map[uint32]struct {
	name  string
	value PostgresValueType
}{
	16:   {"bool", PostgresTypeBoolean},
	17:   {"bytea", PostgresTypeBytes},
	18:   {"char", PostgresTypeText},
	19:   {"name", PostgresTypeText},
	20:   {"int8", PostgresTypeNumber},
	21:   {"int2", PostgresTypeNumber},
	23:   {"int4", PostgresTypeNumber},
	25:   {"text", PostgresTypeText},
	26:   {"oid", PostgresTypeNumber},
	114:  {"json", PostgresTypeText},
	142:  {"xml", PostgresTypeText},
	700:  {"float4", PostgresTypeNumber},
	701:  {"float8", PostgresTypeNumber},
	1042: {"bpchar", PostgresTypeText},
	1043: {"varchar", PostgresTypeText},
	1082: {"date", PostgresTypeDate},
	1083: {"time", PostgresTypeText},
	1114: {"timestamp", PostgresTypeTimestamp},
	1184: {"timestamptz", PostgresTypeTimestamp},
	1186: {"interval", PostgresTypeText},
	1266: {"timetz", PostgresTypeText},
	1700: {"numeric", PostgresTypeNumber},
	2950: {"uuid", PostgresTypeText},
	3802: {"jsonb", PostgresTypeText},
}

func postgresTypeName(oid uint32) string {
	if info, ok := postgresTypeTable[oid]; ok {
		return info.name
	}
	return fmt.Sprintf("oid:%d", oid)
}

func postgresValueTypeForOID(oid uint32) PostgresValueType {
	if info, ok := postgresTypeTable[oid]; ok {
		return info.value
	}
	return PostgresTypeText
}

// CanonicalizePostgresValue validates and canonicalizes a typed value.
