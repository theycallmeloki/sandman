package connectors

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func pgTestSchema() PostgresSchema {
	return PostgresSchema{Columns: []PostgresColumn{
		{Ordinal: 1, Name: "id", Type: "int4", TypeOID: 23, TypeSize: 4, TypeModifier: -1},
		{Ordinal: 2, Name: "updated_at", Type: "timestamptz", TypeOID: 1184, TypeSize: 8, TypeModifier: -1},
		{Ordinal: 3, Name: "title", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1},
		{Ordinal: 4, Name: "body", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1},
	}}
}

func pgTestSchemaFingerprint(t *testing.T) string {
	t.Helper()
	fp, err := pgTestSchema().Fingerprint()
	if err != nil {
		t.Fatalf("schema fingerprint: %v", err)
	}
	return fp
}

func validPostgresCheckpoint(t *testing.T) PostgresCheckpoint {
	t.Helper()
	return PostgresCheckpoint{
		SchemaVersion:     PostgresCheckpointSchemaVersion,
		Provider:          postgresProviderName,
		Mode:              "cursor",
		SchemaFingerprint: pgTestSchemaFingerprint(t),
		CursorColumns:     []string{"updated_at", "id"},
		CursorValues: []PostgresValue{
			{Type: PostgresTypeTimestamp, Value: "2026-12-21T08:00:00Z"},
			{Type: PostgresTypeNumber, Value: "42"},
		},
		CommittedManifestDigest: strings.Repeat("a", 64),
		RowCount:                3,
	}
}

func pgCPCloneMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func pgCPMapWith(in map[string]string, key, value string) map[string]string {
	out := pgCPCloneMap(in)
	out[key] = value
	return out
}

func pgCPMapWithout(in map[string]string, key string) map[string]string {
	out := pgCPCloneMap(in)
	delete(out, key)
	return out
}

func TestPostgresCheckpointCodecAndValidation(t *testing.T) {
	cp := validPostgresCheckpoint(t)
	encoded, err := EncodePostgresCheckpoint(cp)
	if err != nil {
		t.Fatalf("EncodePostgresCheckpoint: %v", err)
	}
	if encoded["provider"] != "postgres" || encoded["mode"] != "cursor" {
		t.Fatalf("encoded = %v", encoded)
	}
	for _, value := range encoded {
		for _, leaked := range []string{"sentinel", "password", "secret-password", "hunter2"} {
			if strings.Contains(value, leaked) {
				t.Fatalf("checkpoint encoded credential-like material %q: %v", leaked, encoded)
			}
		}
	}
	decoded, err := DecodePostgresCheckpoint(encoded)
	if err != nil {
		t.Fatalf("DecodePostgresCheckpoint: %v", err)
	}
	if !reflect.DeepEqual(decoded, cp) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", decoded, cp)
	}
	// Uppercase digests normalize to lowercase.
	upper := pgCPCloneMap(encoded)
	upper["schemaFingerprint"] = strings.ToUpper(cp.SchemaFingerprint)
	upper["committedManifestDigest"] = strings.ToUpper(cp.CommittedManifestDigest)
	decoded, err = DecodePostgresCheckpoint(upper)
	if err != nil || decoded.SchemaFingerprint != strings.ToLower(cp.SchemaFingerprint) || decoded.CommittedManifestDigest != strings.ToLower(cp.CommittedManifestDigest) {
		t.Fatalf("uppercase digest decode = %+v err=%v", decoded, err)
	}

	// Cursor-less cursor checkpoint (before the first combined commit) and
	// full-mode checkpoints round trip.
	noCursor := cp
	noCursor.CursorColumns = nil
	noCursor.CursorValues = nil
	noCursor.RowCount = 0
	encNoCursor, err := EncodePostgresCheckpoint(noCursor)
	if err != nil {
		t.Fatalf("encode cursorless: %v", err)
	}
	decNoCursor, err := DecodePostgresCheckpoint(encNoCursor)
	if err != nil || !reflect.DeepEqual(decNoCursor, noCursor) {
		t.Fatalf("cursorless decode = %+v err=%v", decNoCursor, err)
	}
	full := cp
	full.Mode = "full"
	full.CursorColumns = nil
	full.CursorValues = nil
	encFull, err := EncodePostgresCheckpoint(full)
	if err != nil {
		t.Fatalf("encode full: %v", err)
	}
	decFull, err := DecodePostgresCheckpoint(encFull)
	if err != nil || !reflect.DeepEqual(decFull, full) {
		t.Fatalf("full decode = %+v err=%v", decFull, err)
	}
	// A nullable cursor column value round trips as a typed null.
	withNull := cp
	withNull.CursorValues = []PostgresValue{
		PostgresNullValue(),
		pgTestValue(t, PostgresTypeNumber, "42"),
	}
	encNull, err := EncodePostgresCheckpoint(withNull)
	if err != nil {
		t.Fatalf("encode null cursor: %v", err)
	}
	decNull, err := DecodePostgresCheckpoint(encNull)
	if err != nil || !reflect.DeepEqual(decNull, withNull) {
		t.Fatalf("null cursor decode = %+v err=%v", decNull, err)
	}

	invalid := []struct {
		name string
		raw  map[string]string
	}{
		{name: "empty", raw: map[string]string{}},
		{name: "missing provider", raw: pgCPMapWithout(encoded, "provider")},
		{name: "wrong provider", raw: pgCPMapWith(encoded, "provider", "s3")},
		{name: "missing schema", raw: pgCPMapWithout(encoded, "schemaVersion")},
		{name: "newer schema", raw: pgCPMapWith(encoded, "schemaVersion", "2")},
		{name: "zero schema", raw: pgCPMapWith(encoded, "schemaVersion", "0")},
		{name: "non-numeric schema", raw: pgCPMapWith(encoded, "schemaVersion", "x")},
		{name: "missing mode", raw: pgCPMapWithout(encoded, "mode")},
		{name: "bad mode", raw: pgCPMapWith(encoded, "mode", "snapshot")},
		{name: "missing fingerprint", raw: pgCPMapWithout(encoded, "schemaFingerprint")},
		{name: "bad fingerprint", raw: pgCPMapWith(encoded, "schemaFingerprint", "not-hex")},
		{name: "missing digest", raw: pgCPMapWithout(encoded, "committedManifestDigest")},
		{name: "bad digest", raw: pgCPMapWith(encoded, "committedManifestDigest", "not-hex")},
		{name: "negative row count", raw: pgCPMapWith(encoded, "rowCount", "-1")},
		{name: "bad row count", raw: pgCPMapWith(encoded, "rowCount", "abc")},
		{name: "cursor columns only", raw: pgCPMapWithout(encoded, "cursorValues")},
		{name: "cursor values only", raw: pgCPMapWithout(encoded, "cursorColumns")},
		{name: "bad cursor columns json", raw: pgCPMapWith(encoded, "cursorColumns", "{")},
		{name: "empty cursor columns", raw: pgCPMapWith(encoded, "cursorColumns", "[]")},
		{name: "bad cursor column identifier", raw: pgCPMapWith(encoded, "cursorColumns", `["bad col","id"]`)},
		{name: "duplicate cursor column", raw: pgCPMapWith(encoded, "cursorColumns", `["id","ID"]`)},
		{name: "too many cursor columns", raw: pgCPMapWith(encoded, "cursorColumns", `["a","b","c","d","e"]`)},
		{name: "bad cursor values json", raw: pgCPMapWith(encoded, "cursorValues", "{")},
		{name: "empty cursor values", raw: pgCPMapWith(encoded, "cursorValues", "[]")},
		{name: "cursor length mismatch", raw: pgCPMapWith(encoded, "cursorValues", `[{"type":"number","value":"1"}]`)},
		{name: "noncanonical cursor value", raw: pgCPMapWith(encoded, "cursorValues", `[{"type":"timestamp","value":"2026-12-21T08:00:00Z"},{"type":"number","value":"01"}]`)},
		{name: "invalid cursor value type", raw: pgCPMapWith(encoded, "cursorValues", `[{"type":"timestamp","value":"2026-12-21T08:00:00Z"},{"type":"bogus","value":"1"}]`)},
		{name: "full mode with cursor", raw: pgCPMapWith(encoded, "mode", "full")},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodePostgresCheckpoint(tc.raw)
			var ae *AdapterError
			if !errors.As(err, &ae) || ae.Code != "checkpoint_incompatible" || ae.Retryable {
				t.Fatalf("err = %#v, want checkpoint_incompatible", err)
			}
		})
	}

	// Encode refuses invalid checkpoints.
	badCases := []struct {
		name string
		cp   PostgresCheckpoint
	}{
		{name: "wrong provider", cp: func() PostgresCheckpoint { c := cp; c.Provider = "s3"; return c }()},
		{name: "newer schema", cp: func() PostgresCheckpoint { c := cp; c.SchemaVersion = PostgresCheckpointSchemaVersion + 1; return c }()},
		{name: "bad mode", cp: func() PostgresCheckpoint { c := cp; c.Mode = "snapshot"; return c }()},
		{name: "missing fingerprint", cp: func() PostgresCheckpoint { c := cp; c.SchemaFingerprint = ""; return c }()},
		{name: "bad digest", cp: func() PostgresCheckpoint { c := cp; c.CommittedManifestDigest = "bad"; return c }()},
		{name: "negative row count", cp: func() PostgresCheckpoint { c := cp; c.RowCount = -1; return c }()},
		{name: "cursor length mismatch", cp: func() PostgresCheckpoint { c := cp; c.CursorValues = c.CursorValues[:1]; return c }()},
		{name: "full with cursor", cp: func() PostgresCheckpoint { c := cp; c.Mode = "full"; return c }()},
		{name: "noncanonical cursor value", cp: func() PostgresCheckpoint {
			c := cp
			c.CursorValues = []PostgresValue{{Type: PostgresTypeTimestamp, Value: "2026-12-21T08:00:00Z"}, {Type: PostgresTypeNumber, Value: "01"}}
			return c
		}()},
	}
	for _, tc := range badCases {
		t.Run("encode-"+tc.name, func(t *testing.T) {
			if _, err := EncodePostgresCheckpoint(tc.cp); err == nil || pgTestErrorCode(err) != "checkpoint_incompatible" {
				t.Fatalf("encode err = %v", err)
			}
		})
	}

	// Outer connector checkpoint helper.
	if out, err := PostgresCheckpointFromConnectorCheckpoint(nil); err != nil || out != nil {
		t.Fatalf("nil outer checkpoint = %+v err=%v", out, err)
	}
	outer := &Checkpoint{SchemaVersion: CheckpointSchemaVersion, Connector: "docs-pg", SourceCheckpoint: encoded}
	got, err := PostgresCheckpointFromConnectorCheckpoint(outer)
	if err != nil || got == nil || !reflect.DeepEqual(*got, cp) {
		t.Fatalf("outer decode = %+v err=%v", got, err)
	}
	if _, err := PostgresCheckpointFromConnectorCheckpoint(&Checkpoint{Connector: "docs-pg"}); err == nil || pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("empty source checkpoint err = %v", err)
	}

	// CursorParams returns an independent copy of the typed cursor tuple.
	params := cp.CursorParams()
	if len(params) != 2 || params[0] != cp.CursorValues[0] || params[1] != cp.CursorValues[1] {
		t.Fatalf("CursorParams = %+v", params)
	}
	params[0].Value = "mutated"
	if cp.CursorValues[0].Value == "mutated" {
		t.Fatal("CursorParams aliased the checkpoint values")
	}
}

func TestPostgresSchemaCanonicalFingerprint(t *testing.T) {
	s := pgTestSchema()
	fp1, err := s.Fingerprint()
	if err != nil || len(fp1) != 64 {
		t.Fatalf("fingerprint = %q err=%v", fp1, err)
	}
	fp2, err := s.Fingerprint()
	if err != nil || fp1 != fp2 {
		t.Fatalf("fingerprint not deterministic: %q vs %q err=%v", fp1, fp2, err)
	}
	// Duplicate result column names are legal SQL and remain part of the
	// canonical schema via their ordinals.
	dup := PostgresSchema{Columns: []PostgresColumn{
		{Ordinal: 1, Name: "id", Type: "int4", TypeOID: 23, TypeSize: 4, TypeModifier: -1},
		{Ordinal: 2, Name: "id", Type: "int8", TypeOID: 20, TypeSize: 8, TypeModifier: -1},
	}}
	if _, err := dup.Fingerprint(); err != nil {
		t.Fatalf("duplicate column schema rejected: %v", err)
	}
	mutations := []struct {
		name string
		edit func(*PostgresSchema)
	}{
		{"name", func(s *PostgresSchema) { s.Columns[2].Name = "headline" }},
		{"type oid", func(s *PostgresSchema) { s.Columns[2].TypeOID = 1043; s.Columns[2].Type = "varchar" }},
		{"type modifier", func(s *PostgresSchema) { s.Columns[3].TypeModifier = 10 }},
		{"column order", func(s *PostgresSchema) {
			s.Columns[0], s.Columns[1] = s.Columns[1], s.Columns[0]
			s.Columns[0].Ordinal = 1
			s.Columns[1].Ordinal = 2
		}},
	}
	for _, m := range mutations {
		t.Run(m.name, func(t *testing.T) {
			changed := pgTestSchema()
			m.edit(&changed)
			fp, err := changed.Fingerprint()
			if err != nil {
				t.Fatalf("fingerprint changed schema: %v", err)
			}
			if fp == fp1 {
				t.Fatalf("fingerprint did not change for %s", m.name)
			}
		})
	}
	invalid := []struct {
		name string
		s    PostgresSchema
	}{
		{"empty", PostgresSchema{}},
		{"bad ordinal", PostgresSchema{Columns: []PostgresColumn{{Ordinal: 2, Name: "id", Type: "int4", TypeOID: 23}}}},
		{"empty name", PostgresSchema{Columns: []PostgresColumn{{Ordinal: 1, Name: "", Type: "int4", TypeOID: 23}}}},
		{"empty type", PostgresSchema{Columns: []PostgresColumn{{Ordinal: 1, Name: "id", Type: "", TypeOID: 23}}}},
	}
	for _, tc := range invalid {
		t.Run("invalid-"+tc.name, func(t *testing.T) {
			if _, err := tc.s.Fingerprint(); err == nil {
				t.Fatalf("invalid schema accepted")
			}
		})
	}
}

func TestPostgresCheckpointValidateConfigSchemaAndPersistence(t *testing.T) {
	cp := validPostgresCheckpoint(t)
	cfg := pgTestConfig("127.0.0.1", 5432)
	if err := cp.ValidateForConfig(cfg); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if err := cp.ValidateForSchema(pgTestSchema()); err != nil {
		t.Fatalf("matching schema rejected: %v", err)
	}

	// Extraction mode mismatch and orderBy mismatch require a checkpoint reset.
	fullCfg := cfg
	fullCfg.Extraction.Mode = "full"
	if err := cp.ValidateForConfig(fullCfg); pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("mode mismatch err = %v", err)
	}
	orderCfg := cfg
	orderCfg.Extraction.OrderBy = []string{"id", "updated_at"}
	if err := cp.ValidateForConfig(orderCfg); pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("orderBy mismatch err = %v", err)
	}
	prefixCfg := cfg
	prefixCfg.Extraction.OrderBy = []string{"updated_at"}
	if err := cp.ValidateForConfig(prefixCfg); pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("orderBy length mismatch err = %v", err)
	}
	// A full-mode checkpoint is accepted by full-mode config and rejected by
	// cursor config.
	fullCP := cp
	fullCP.Mode = "full"
	fullCP.CursorColumns = nil
	fullCP.CursorValues = nil
	if err := fullCP.ValidateForConfig(fullCfg); err != nil {
		t.Fatalf("full checkpoint/config rejected: %v", err)
	}
	if err := fullCP.ValidateForConfig(cfg); pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("full checkpoint cursor config err = %v", err)
	}
	// Invalid checkpoint shape fails with checkpoint_incompatible.
	badProvider := cp
	badProvider.Provider = "s3"
	if err := badProvider.ValidateForConfig(cfg); pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("provider mismatch err = %v", err)
	}
	newer := cp
	newer.SchemaVersion = PostgresCheckpointSchemaVersion + 1
	if err := newer.ValidateForConfig(cfg); pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("newer schema err = %v", err)
	}

	// Schema fingerprint changes block with schema_changed (never
	// checkpoint_incompatible) and never silently reinterpret the cursor.
	renamed := pgTestSchema()
	renamed.Columns[2].Name = "headline"
	err := cp.ValidateForSchema(renamed)
	var ae *AdapterError
	if !errors.As(err, &ae) || ae.Code != "schema_changed" || ae.Retryable {
		t.Fatalf("changed schema err = %v", err)
	}
	retyped := pgTestSchema()
	retyped.Columns[1].TypeOID = 1114
	retyped.Columns[1].Type = "timestamp"
	if err := cp.ValidateForSchema(retyped); pgTestErrorCode(err) != "schema_changed" {
		t.Fatalf("changed type err = %v", err)
	}
	if err := cp.ValidateForSchema(PostgresSchema{}); pgTestErrorCode(err) != "schema_changed" {
		t.Fatalf("invalid schema err = %v", err)
	}

	// Durable store persistence survives a fresh Store instance (restart) and
	// preserves the typed cursor tuple for resume.
	stateDir := t.TempDir()
	store := NewStore(stateDir)
	encoded, err := EncodePostgresCheckpoint(cp)
	if err != nil {
		t.Fatal(err)
	}
	const sentinel = "sentinel-postgres-checkpoint-secret"
	outer := &Checkpoint{
		SchemaVersion:           CheckpointSchemaVersion,
		Connector:               "docs-pg",
		DefinitionVersion:       1,
		SpecHash:                strings.Repeat("b", 64),
		SourceIdentityHash:      "identity-pg-1",
		SourceCheckpoint:        encoded,
		CommittedManifestDigest: cp.CommittedManifestDigest,
		CommittedHead:           "commit-pg-1",
		LastRunID:               "run-pg-1",
		UpdatedAt:               time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
	}
	if err := store.saveCheckpoint(outer); err != nil {
		t.Fatalf("saveCheckpoint: %v", err)
	}
	raw, err := os.ReadFile(store.checkpointPath("docs-pg"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{sentinel, "password", "pg-secret"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("checkpoint file leaked %q: %s", leaked, raw)
		}
	}
	reopened := NewStore(stateDir)
	loaded, err := reopened.loadCheckpoint("docs-pg")
	if err != nil || loaded == nil {
		t.Fatalf("loadCheckpoint = %+v err=%v", loaded, err)
	}
	decoded, err := PostgresCheckpointFromConnectorCheckpoint(loaded)
	if err != nil || !reflect.DeepEqual(*decoded, cp) {
		t.Fatalf("persisted checkpoint decode = %+v err=%v", decoded, err)
	}
	if loaded.CommittedManifestDigest != cp.CommittedManifestDigest || loaded.CommittedHead != "commit-pg-1" {
		t.Fatalf("persisted checkpoint fields = %+v", loaded)
	}
	if err := decoded.ValidateForConfig(cfg); err != nil {
		t.Fatalf("resumed checkpoint config validation: %v", err)
	}
	if err := decoded.ValidateForSchema(pgTestSchema()); err != nil {
		t.Fatalf("resumed checkpoint schema validation: %v", err)
	}
	resumeParams := decoded.CursorParams()
	if len(resumeParams) != 2 || resumeParams[0].Value != "2026-12-21T08:00:00Z" || resumeParams[1].Value != "42" {
		t.Fatalf("resumed cursor params = %+v", resumeParams)
	}

	// A later batch advances the durable cursor and manifest digest; reopening
	// the store observes the new committed checkpoint.
	next := cp
	next.CursorValues = []PostgresValue{
		{Type: PostgresTypeTimestamp, Value: "2026-12-21T09:00:00Z"},
		{Type: PostgresTypeNumber, Value: "84"},
	}
	next.CommittedManifestDigest = strings.Repeat("c", 64)
	next.RowCount = 6
	nextEncoded, err := EncodePostgresCheckpoint(next)
	if err != nil {
		t.Fatal(err)
	}
	outer.SourceCheckpoint = nextEncoded
	outer.CommittedManifestDigest = next.CommittedManifestDigest
	outer.LastRunID = "run-pg-2"
	if err := store.saveCheckpoint(outer); err != nil {
		t.Fatalf("saveCheckpoint second batch: %v", err)
	}
	reopened2 := NewStore(stateDir)
	loaded2, err := reopened2.loadCheckpoint("docs-pg")
	if err != nil || loaded2 == nil {
		t.Fatalf("loadCheckpoint second batch = %+v err=%v", loaded2, err)
	}
	decoded2, err := PostgresCheckpointFromConnectorCheckpoint(loaded2)
	if err != nil || !reflect.DeepEqual(*decoded2, next) {
		t.Fatalf("second batch decode = %+v err=%v", decoded2, err)
	}

	// A failed encode never overwrites the durable checkpoint; a corrupt
	// checkpoint file is refused with checkpoint_incompatible on restart.
	if _, err := EncodePostgresCheckpoint(PostgresCheckpoint{Provider: "s3"}); err == nil {
		t.Fatal("invalid checkpoint encoded")
	}
	loaded3, err := reopened2.loadCheckpoint("docs-pg")
	if err != nil || loaded3 == nil || loaded3.LastRunID != "run-pg-2" {
		t.Fatalf("checkpoint changed after failed encode: %+v err=%v", loaded3, err)
	}
	if err := os.WriteFile(reopened2.checkpointPath("docs-pg"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	corruptStore := NewStore(stateDir)
	if _, err := corruptStore.loadCheckpoint("docs-pg"); err == nil || pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("corrupt checkpoint err = %v", err)
	}
}
