package connectors

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

// PostgreSQL materialization and manifest codec.
//
// Query rows are materialized as canonical JSON objects (sorted keys,
// explicit nulls, canonical typed values) in NDJSON with LF. The complete
// current snapshot is partitioned into deterministic fixed shards; each shard
// is sorted by primary key. A batch merges changed rows into the affected
// shards, reuses unchanged shard content, and writes a deterministic manifest.
// The manifest contains no timestamps so unchanged snapshots have stable
// digests.

const (
	// PostgresManifestSchemaVersion is the current PostgreSQL source-manifest
	// schema version.
	PostgresManifestSchemaVersion = 1
	// PostgresShardCount is the fixed number of hash-partitioned shards used
	// for cursor-mode materialization and sorted-range sharding in full mode.
	PostgresShardCount = 16
)

// PostgresManifestShard describes one immutable NDJSON shard of the current
// snapshot.
type PostgresManifestShard struct {
	Index    int    `json:"index"`
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	RowCount int    `json:"rowCount"`
}

// PostgresManifest is the deterministic source manifest committed alongside
// the materialized shards. Secret values and timestamps never appear here.
type PostgresManifest struct {
	SchemaVersion     int                     `json:"schemaVersion"`
	Provider          string                  `json:"provider"`
	Mode              string                  `json:"mode"`
	SchemaFingerprint string                  `json:"schemaFingerprint"`
	Schema            PostgresSchema          `json:"schema"`
	PrimaryKey        []string                `json:"primaryKey"`
	ShardCount        int                     `json:"shardCount"`
	Shards            []PostgresManifestShard `json:"shards"`
	RowCount          int64                   `json:"rowCount"`
	TotalBytes        int64                   `json:"totalBytes"`
}

func (m PostgresManifest) normalized() PostgresManifest {
	out := m
	out.PrimaryKey = append([]string{}, m.PrimaryKey...)
	out.Schema.Columns = append([]PostgresColumn{}, m.Schema.Columns...)
	out.Shards = append([]PostgresManifestShard{}, m.Shards...)
	sort.Slice(out.Shards, func(i, j int) bool { return out.Shards[i].Index < out.Shards[j].Index })
	return out
}

// Bytes returns deterministic canonical JSON for the manifest.
func (m PostgresManifest) Bytes() ([]byte, error) {
	n := m.normalized()
	if n.Shards == nil {
		n.Shards = []PostgresManifestShard{}
	}
	if n.PrimaryKey == nil {
		n.PrimaryKey = []string{}
	}
	return json.Marshal(n)
}

// Digest returns the lowercase SHA-256 of the canonical manifest bytes.
func (m PostgresManifest) Digest() (string, []byte, error) {
	b, err := m.Bytes()
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), b, nil
}

func postgresShardRelPath(index int) string {
	return fmt.Sprintf("shards/shard-%02d.ndjson", index)
}

func postgresShardPathFor(decl client.Connector, index int) string {
	rel := postgresShardRelPath(index)
	if decl.Target.PathPrefix == "" {
		return rel
	}
	return strings.TrimSuffix(decl.Target.PathPrefix, "/") + "/" + rel
}

func postgresManifestPath(decl client.Connector) string {
	if decl.Target.ManifestPath != "" {
		return decl.Target.ManifestPath
	}
	return ".sandman/connector-manifest.json"
}

func postgresCursorShardIndex(pkKey string) int {
	sum := sha256.Sum256([]byte(pkKey))
	n := int(sum[0])<<24 | int(sum[1])<<16 | int(sum[2])<<8 | int(sum[3])
	if n < 0 {
		n = -n
	}
	return n % PostgresShardCount
}

func postgresColumnValueType(col PostgresColumn) PostgresValueType {
	if col.TypeOID != 0 {
		if _, ok := postgresTypeTable[col.TypeOID]; ok {
			return postgresValueTypeForOID(col.TypeOID)
		}
	}
	switch col.Type {
	case "bool":
		return PostgresTypeBoolean
	case "int2", "int4", "int8", "float4", "float8", "numeric", "oid":
		return PostgresTypeNumber
	case "date":
		return PostgresTypeDate
	case "timestamp", "timestamptz":
		return PostgresTypeTimestamp
	case "bytea":
		return PostgresTypeBytes
	default:
		return PostgresTypeText
	}
}

func postgresJSONString(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func isCanonicalJSONNumber(s string) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '-' {
		i++
		if i >= len(s) {
			return false
		}
	}
	if s[i] == '0' {
		i++
	} else if s[i] >= '1' && s[i] <= '9' {
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		if i >= len(s) || s[i] < '0' || s[i] > '9' {
			return false
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	return i == len(s)
}

func encodePostgresValueJSON(v PostgresValue) ([]byte, error) {
	switch v.Type {
	case PostgresTypeNull:
		return []byte("null"), nil
	case PostgresTypeBoolean:
		switch v.Value {
		case "true":
			return []byte("true"), nil
		case "false":
			return []byte("false"), nil
		}
		return nil, fmt.Errorf("invalid boolean value %q", v.Value)
	case PostgresTypeNumber:
		if isCanonicalJSONNumber(v.Value) {
			return []byte(v.Value), nil
		}
		return postgresJSONString(v.Value)
	default:
		return postgresJSONString(v.Value)
	}
}

// encodePostgresRow encodes one typed row as a canonical JSON object with
// keys sorted by column name.
func encodePostgresRow(schema PostgresSchema, row []PostgresValue) ([]byte, error) {
	if len(row) != len(schema.Columns) {
		return nil, fmt.Errorf("row has %d values for %d columns", len(row), len(schema.Columns))
	}
	order := make([]int, len(schema.Columns))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		return schema.Columns[order[i]].Name < schema.Columns[order[j]].Name
	})
	var buf bytes.Buffer
	buf.WriteByte('{')
	for n, idx := range order {
		if n > 0 {
			buf.WriteByte(',')
		}
		key, err := postgresJSONString(schema.Columns[idx].Name)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		val, err := encodePostgresValueJSON(row[idx])
		if err != nil {
			return nil, err
		}
		buf.Write(val)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func encodePostgresRowsNDJSON(schema PostgresSchema, rows [][]PostgresValue) ([]byte, error) {
	var buf bytes.Buffer
	for _, row := range rows {
		line, err := encodePostgresRow(schema, row)
		if err != nil {
			return nil, err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

func decodePostgresJSONValue(typ PostgresValueType, raw json.RawMessage) (PostgresValue, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "null" {
		return PostgresNullValue(), nil
	}
	var s string
	switch typ {
	case PostgresTypeNumber:
		if strings.HasPrefix(trimmed, `"`) {
			if err := json.Unmarshal(raw, &s); err != nil {
				return PostgresValue{}, fmt.Errorf("invalid number string: %v", err)
			}
		} else {
			s = trimmed
		}
	case PostgresTypeBoolean:
		if strings.HasPrefix(trimmed, `"`) {
			if err := json.Unmarshal(raw, &s); err != nil {
				return PostgresValue{}, fmt.Errorf("invalid boolean string: %v", err)
			}
		} else {
			s = trimmed
		}
	default:
		if err := json.Unmarshal(raw, &s); err != nil {
			return PostgresValue{}, fmt.Errorf("value must be a JSON string: %v", err)
		}
	}
	v, err := CanonicalizePostgresValue(typ, s)
	if err != nil {
		return PostgresValue{}, err
	}
	return v, nil
}

func decodePostgresRowsNDJSON(schema PostgresSchema, data []byte) ([][]PostgresValue, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != '\n' {
		return nil, fmt.Errorf("NDJSON shard is missing its trailing LF")
	}
	body := data[:len(data)-1]
	lines := bytes.Split(body, []byte("\n"))
	rows := make([][]PostgresValue, 0, len(lines))
	colIdx := make(map[string]int, len(schema.Columns))
	for i, col := range schema.Columns {
		if _, exists := colIdx[col.Name]; exists {
			return nil, fmt.Errorf("schema contains duplicate column %q", col.Name)
		}
		colIdx[col.Name] = i
	}
	for lineNo, line := range lines {
		if len(line) == 0 {
			return nil, fmt.Errorf("NDJSON shard has an empty line at %d", lineNo+1)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(line, &obj); err != nil {
			return nil, fmt.Errorf("NDJSON shard line %d is invalid: %v", lineNo+1, err)
		}
		if len(obj) != len(schema.Columns) {
			return nil, fmt.Errorf("NDJSON shard line %d has %d columns, want %d", lineNo+1, len(obj), len(schema.Columns))
		}
		row := make([]PostgresValue, len(schema.Columns))
		for name, raw := range obj {
			idx, ok := colIdx[name]
			if !ok {
				return nil, fmt.Errorf("NDJSON shard line %d has unknown column %q", lineNo+1, name)
			}
			v, err := decodePostgresJSONValue(postgresColumnValueType(schema.Columns[idx]), raw)
			if err != nil {
				return nil, fmt.Errorf("NDJSON shard line %d column %q: %v", lineNo+1, name, err)
			}
			row[idx] = v
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func postgresRowEqual(a, b []PostgresValue) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].Value != b[i].Value {
			return false
		}
	}
	return true
}

func postgresRowPKKey(row []PostgresValue, pkIdx []int) (string, error) {
	vals := make([]PostgresValue, len(pkIdx))
	for i, idx := range pkIdx {
		vals[i] = row[idx]
	}
	b, err := json.Marshal(vals)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func comparePostgresValues(a, b PostgresValue) (int, error) {
	if a.Type == PostgresTypeNull || b.Type == PostgresTypeNull {
		if a.Type == b.Type {
			return 0, nil
		}
		if a.Type == PostgresTypeNull {
			return -1, nil
		}
		return 1, nil
	}
	if a.Type != b.Type {
		return 0, fmt.Errorf("cannot compare %s with %s", a.Type, b.Type)
	}
	switch a.Type {
	case PostgresTypeBoolean:
		if a.Value == b.Value {
			return 0, nil
		}
		if a.Value == "false" {
			return -1, nil
		}
		return 1, nil
	case PostgresTypeNumber:
		return comparePostgresNumbers(a.Value, b.Value)
	case PostgresTypeTimestamp:
		ta, err := time.Parse(time.RFC3339Nano, a.Value)
		if err != nil {
			return 0, err
		}
		tb, err := time.Parse(time.RFC3339Nano, b.Value)
		if err != nil {
			return 0, err
		}
		if ta.Before(tb) {
			return -1, nil
		}
		if ta.After(tb) {
			return 1, nil
		}
		return 0, nil
	case PostgresTypeDate:
		ta, err := time.Parse("2006-01-02", a.Value)
		if err != nil {
			return 0, err
		}
		tb, err := time.Parse("2006-01-02", b.Value)
		if err != nil {
			return 0, err
		}
		if ta.Before(tb) {
			return -1, nil
		}
		if ta.After(tb) {
			return 1, nil
		}
		return 0, nil
	default:
		if a.Value < b.Value {
			return -1, nil
		}
		if a.Value > b.Value {
			return 1, nil
		}
		return 0, nil
	}
}

func comparePostgresNumbers(a, b string) (int, error) {
	special := func(s string) (int, bool) {
		switch s {
		case "-Infinity":
			return -1, true
		case "Infinity":
			return 1, true
		case "NaN":
			return 0, true
		}
		return 0, false
	}
	sa, oka := special(a)
	sb, okb := special(b)
	if oka || okb {
		if a == b {
			return 0, nil
		}
		if !oka && !okb {
			// handled below
		} else {
			if a == "NaN" || b == "NaN" {
				return 0, nil
			}
			if oka && okb {
				if sa < sb {
					return -1, nil
				}
				if sa > sb {
					return 1, nil
				}
			}
			if oka {
				return sa, nil
			}
			return sb, nil
		}
	}
	ra, ok := new(big.Rat).SetString(a)
	if !ok {
		return 0, fmt.Errorf("invalid numeric %q", a)
	}
	rb, ok := new(big.Rat).SetString(b)
	if !ok {
		return 0, fmt.Errorf("invalid numeric %q", b)
	}
	return ra.Cmp(rb), nil
}

func comparePostgresRowColumns(a, b []PostgresValue, idx []int) (int, error) {
	for _, i := range idx {
		cmp, err := comparePostgresValues(a[i], b[i])
		if err != nil {
			return 0, err
		}
		if cmp != 0 {
			return cmp, nil
		}
	}
	return 0, nil
}

func comparePostgresCursorTuples(a, b []PostgresValue) (int, error) {
	if len(a) != len(b) {
		return 0, fmt.Errorf("cursor tuple length mismatch")
	}
	for i := range a {
		cmp, err := comparePostgresValues(a[i], b[i])
		if err != nil {
			return 0, err
		}
		if cmp != 0 {
			return cmp, nil
		}
	}
	return 0, nil
}

func maxPostgresCursor(prior, next []PostgresValue) ([]PostgresValue, error) {
	if len(prior) == 0 {
		return append([]PostgresValue(nil), next...), nil
	}
	if len(next) == 0 {
		return append([]PostgresValue(nil), prior...), nil
	}
	cmp, err := comparePostgresCursorTuples(prior, next)
	if err != nil {
		return nil, err
	}
	if cmp >= 0 {
		return append([]PostgresValue(nil), prior...), nil
	}
	return append([]PostgresValue(nil), next...), nil
}

func sortPostgresRows(schema PostgresSchema, rows [][]PostgresValue, pkIdx []int) error {
	var sortErr error
	idx := pkIdx
	if len(idx) == 0 {
		idx = make([]int, len(schema.Columns))
		for i := range idx {
			idx[i] = i
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		cmp, err := comparePostgresRowColumns(rows[i], rows[j], idx)
		if err != nil && sortErr == nil {
			sortErr = err
		}
		if cmp != 0 {
			return cmp < 0
		}
		ea, _ := encodePostgresRow(schema, rows[i])
		eb, _ := encodePostgresRow(schema, rows[j])
		return bytes.Compare(ea, eb) < 0
	})
	return sortErr
}

// resolvePostgresColumnIndex resolves a configured column name against the
// inspected result schema, stripping an optional table qualifier and matching
// case-insensitively when there is no exact match.
func resolvePostgresColumnIndex(schema PostgresSchema, configured string) (int, error) {
	base := configured
	if j := strings.LastIndex(base, "."); j >= 0 {
		base = base[j+1:]
	}
	exact := -1
	for i, col := range schema.Columns {
		if col.Name == configured || col.Name == base {
			if exact >= 0 {
				return -1, fmt.Errorf("column %q is ambiguous in the result schema", configured)
			}
			exact = i
		}
	}
	if exact >= 0 {
		return exact, nil
	}
	lower := strings.ToLower(base)
	match := -1
	for i, col := range schema.Columns {
		if strings.ToLower(col.Name) == lower {
			if match >= 0 {
				return -1, fmt.Errorf("column %q is ambiguous in the result schema", configured)
			}
			match = i
		}
	}
	if match < 0 {
		return -1, fmt.Errorf("column %q is not present in the result schema", configured)
	}
	return match, nil
}

func validatePostgresSchemaForMaterialization(schema PostgresSchema) error {
	if len(schema.Columns) == 0 {
		return fmt.Errorf("PostgreSQL result schema has no columns")
	}
	seen := map[string]bool{}
	for _, col := range schema.Columns {
		if col.Name == "" {
			return fmt.Errorf("PostgreSQL result schema has an empty column name")
		}
		if seen[col.Name] {
			return fmt.Errorf("PostgreSQL result schema contains duplicate column %q", col.Name)
		}
		seen[col.Name] = true
	}
	return nil
}

func resolvePostgresColumnIndices(schema PostgresSchema, names []string, field string) ([]int, error) {
	out := make([]int, len(names))
	for i, name := range names {
		idx, err := resolvePostgresColumnIndex(schema, name)
		if err != nil {
			return nil, &AdapterError{Code: "schema_changed", Message: fmt.Sprintf("%s: %v", field, err), Retryable: false}
		}
		out[i] = idx
	}
	return out, nil
}

func effectivePostgresPrimaryKeyNames(cfg PostgresConfig, schema PostgresSchema) []string {
	if len(cfg.Extraction.PrimaryKey) > 0 {
		return append([]string(nil), cfg.Extraction.PrimaryKey...)
	}
	names := make([]string, 0, len(schema.Columns))
	for _, col := range schema.Columns {
		names = append(names, col.Name)
	}
	return names
}

func postgresRowsByteSize(schema PostgresSchema, rows [][]PostgresValue) (int64, error) {
	var total int64
	for _, row := range rows {
		line, err := encodePostgresRow(schema, row)
		if err != nil {
			return 0, err
		}
		total += int64(len(line)) + 1
	}
	return total, nil
}

func postgresShardRowsCount(entries map[int]PostgresManifestShard) (int64, int64) {
	var rows, bytesTotal int64
	for _, e := range entries {
		rows += int64(e.RowCount)
		bytesTotal += e.Size
	}
	return rows, bytesTotal
}

func buildPostgresManifest(cfg PostgresConfig, schema PostgresSchema, schemaFP string, pkNames []string, entries map[int]PostgresManifestShard) PostgresManifest {
	shards := make([]PostgresManifestShard, 0, len(entries))
	for _, e := range entries {
		shards = append(shards, e)
	}
	sort.Slice(shards, func(i, j int) bool { return shards[i].Index < shards[j].Index })
	rows, bytesTotal := postgresShardRowsCount(entries)
	return PostgresManifest{
		SchemaVersion:     PostgresManifestSchemaVersion,
		Provider:          postgresProviderName,
		Mode:              cfg.Extraction.Mode,
		SchemaFingerprint: schemaFP,
		Schema:            PostgresSchema{Columns: append([]PostgresColumn{}, schema.Columns...)},
		PrimaryKey:        append([]string(nil), pkNames...),
		ShardCount:        PostgresShardCount,
		Shards:            shards,
		RowCount:          rows,
		TotalBytes:        bytesTotal,
	}
}

func postgresShardEntryMap(m *PostgresManifest) map[int]PostgresManifestShard {
	out := map[int]PostgresManifestShard{}
	if m == nil {
		return out
	}
	for _, s := range m.Shards {
		out[s.Index] = s
	}
	return out
}
