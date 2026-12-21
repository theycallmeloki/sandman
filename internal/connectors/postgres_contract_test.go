package connectors

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

// Contract fixtures for the PostgreSQL source connector. Declarations under
// testdata/postgres exercise strict schema validation, non-secret config
// mapping, secret references, query/column mapping, and checkpoint
// compatibility without a real database server.

func postgresFixtureDecl(t *testing.T, name string) *client.Connector {
	t.Helper()
	decl, rep := ParseFile(filepath.Join("testdata", "postgres", name))
	if !rep.Valid {
		t.Fatalf("fixture %s invalid: %+v", name, rep.Diagnostics)
	}
	if len(rep.Diagnostics) != 0 {
		t.Fatalf("fixture %s returned diagnostics: %+v", name, rep.Diagnostics)
	}
	return decl
}

func TestPostgresContractFixturesConfigurationSecretsAndQueryMapping(t *testing.T) {
	const passwordSentinel = "dummy-postgres-fixture-password"
	const caSentinel = "dummy-postgres-fixture-ca"
	schema := pgTestSchema()

	type fixtureContract struct {
		file           string
		mode           string
		sslMode        string
		caRef          string
		secretRefs     []string
		overlap        time.Duration
		pageSize       int
		maxRows        int
		maxBytes       int64
		statementLimit time.Duration
		retry          PostgresRetryPolicy
		manifestPath   string
	}
	cases := []fixtureContract{
		{
			file:           "cursor.yaml",
			mode:           "cursor",
			sslMode:        "verify-full",
			caRef:          "pg-ca",
			secretRefs:     []string{"pg-password", "pg-ca"},
			overlap:        5 * time.Minute,
			pageSize:       1000,
			maxRows:        10000,
			maxBytes:       64 << 20,
			statementLimit: 10 * time.Minute,
			retry:          PostgresRetryPolicy{MaxAttempts: 3, InitialBackoff: time.Second, MaxBackoff: time.Minute},
			manifestPath:   ".sandman/connector-manifest.json",
		},
		{
			file:           "full.yaml",
			mode:           "full",
			sslMode:        "require",
			secretRefs:     []string{"pg-password"},
			pageSize:       500,
			maxRows:        5000,
			maxBytes:       32 << 20,
			statementLimit: 5 * time.Minute,
			retry:          PostgresRetryPolicy{MaxAttempts: 2, InitialBackoff: 500 * time.Millisecond, MaxBackoff: 30 * time.Second},
			manifestPath:   ".sandman/connector-manifest.json",
		},
		{
			file:           "with-query.yaml",
			mode:           "cursor",
			sslMode:        "verify-full",
			caRef:          "pg-ca",
			secretRefs:     []string{"pg-password", "pg-ca"},
			overlap:        0,
			pageSize:       defaultPostgresPageSize,
			maxRows:        defaultPostgresMaxRowsCommit,
			maxBytes:       defaultPostgresMaxBytesCommit,
			statementLimit: 30 * time.Minute,
			retry:          PostgresRetryPolicy{MaxAttempts: 1, InitialBackoff: time.Second, MaxBackoff: time.Minute},
			manifestPath:   ".sandman/postgres-manifest.json",
		},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			decl := postgresFixtureDecl(t, tc.file)
			if decl.Source.Type != "postgres" || decl.Source.Host != "db.internal" || decl.Source.Database != "analytics" || decl.Source.Username != "reporter" {
				t.Fatalf("declaration source = %+v", decl.Source)
			}
			if decl.Source.Password == nil || decl.Source.Password.SecretRef != "pg-password" {
				t.Fatalf("password ref = %+v", decl.Source.Password)
			}
			if decl.Source.CACertSecretRef != tc.caRef {
				t.Fatalf("caCertSecretRef = %q, want %q", decl.Source.CACertSecretRef, tc.caRef)
			}
			if decl.Target.ManifestPath != tc.manifestPath {
				t.Fatalf("manifestPath = %q, want %q", decl.Target.ManifestPath, tc.manifestPath)
			}
			if got := SecretNames(*decl); !reflect.DeepEqual(got, tc.secretRefs) {
				t.Fatalf("SecretNames = %v, want %v", got, tc.secretRefs)
			}
			refs := RequiredSecretRefs(*decl)
			if len(refs) != len(tc.secretRefs) || refs[0].Kind != "postgres-password" || refs[0].Field != "source.password" {
				t.Fatalf("RequiredSecretRefs = %+v", refs)
			}
			if tc.caRef != "" && (len(refs) != 2 || refs[1].Kind != "postgres-ca-cert" || refs[1].Field != "source.caCertSecretRef") {
				t.Fatalf("RequiredSecretRefs = %+v", refs)
			}

			cfg, err := PostgresConfigFromConnector(*decl)
			if err != nil {
				t.Fatalf("PostgresConfigFromConnector: %v", err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("config Validate: %v", err)
			}
			if cfg.Port != defaultPostgresPort || cfg.SSLMode != tc.sslMode || cfg.CACertSecretRef != tc.caRef || cfg.Username != "reporter" {
				t.Fatalf("config = %+v", cfg)
			}
			if cfg.Extraction.Mode != tc.mode || cfg.Extraction.Overlap != tc.overlap || cfg.Extraction.PageSize != tc.pageSize || cfg.Extraction.MaxRowsPerCommit != tc.maxRows || cfg.Extraction.MaxBytesPerCommit != tc.maxBytes || cfg.Extraction.OutputFormat != "ndjson" {
				t.Fatalf("extraction = %+v", cfg.Extraction)
			}
			if cfg.StatementTimeout != tc.statementLimit || cfg.ConnectTimeout != defaultPostgresConnectTimeout || cfg.Retry != tc.retry {
				t.Fatalf("timeouts/retry = %v/%v %+v", cfg.ConnectTimeout, cfg.StatementTimeout, cfg.Retry)
			}
			if err := ValidatePostgresQuery(cfg.Extraction.Query); err != nil {
				t.Fatalf("fixture query rejected: %v", err)
			}
			orderIdx, err := resolvePostgresColumnIndices(schema, cfg.Extraction.OrderBy, "source.extraction.orderBy")
			if err != nil || !reflect.DeepEqual(orderIdx, []int{1, 0}) {
				t.Fatalf("orderBy mapping = %v err=%v", orderIdx, err)
			}
			pkNames := effectivePostgresPrimaryKeyNames(cfg, schema)
			pkIdx, err := resolvePostgresColumnIndices(schema, pkNames, "source.extraction.primaryKey")
			if err != nil || !reflect.DeepEqual(pkIdx, []int{0}) {
				t.Fatalf("primaryKey mapping = %v err=%v", pkIdx, err)
			}

			secrets := map[string]map[string]string{
				"pg-password": {"password": passwordSentinel},
				"pg-ca":       {"caCert": caSentinel},
			}
			lookup := secretLookupFromMap(secrets)
			statuses := CheckSecretStatuses(*decl, lookup)
			if len(statuses) != len(tc.secretRefs) {
				t.Fatalf("secret statuses = %+v", statuses)
			}
			for i, st := range statuses {
				if !st.Resolved || st.Outcome != "resolved" || st.Name != tc.secretRefs[i] {
					t.Fatalf("secret status %d = %+v", i, st)
				}
			}
			creds, resolved, rerr := ResolveSecrets(*decl, lookup)
			if rerr != nil || len(resolved) != len(tc.secretRefs) || creds.PostgresPassword != passwordSentinel {
				t.Fatalf("ResolveSecrets = %+v/%+v/%v", creds, resolved, rerr)
			}
			if tc.caRef != "" && creds.PostgresCACert != caSentinel {
				t.Fatalf("resolved CA mismatch")
			}
			redacted := creds.Redact("connect failed with " + passwordSentinel + " url postgres://u:p@db/x password=" + passwordSentinel)
			if strings.Contains(redacted, passwordSentinel) || strings.Contains(redacted, "u:p") {
				t.Fatalf("redaction leaked credential: %q", redacted)
			}
			dsn, err := PostgresRedactedDSN(cfg)
			if err != nil || !strings.Contains(dsn, "host='db.internal'") || !strings.Contains(dsn, "password='[REDACTED]'") || strings.Contains(dsn, passwordSentinel) {
				t.Fatalf("redacted DSN = %q err=%v", dsn, err)
			}

			// A missing referenced secret fails closed with no value leakage.
			delete(secrets, "pg-password")
			_, _, rerr = ResolveSecrets(*decl, lookup)
			if rerr == nil || rerr.Code != "secret_missing" || strings.Contains(rerr.Message, passwordSentinel) {
				t.Fatalf("missing password result = %+v", rerr)
			}
			statuses = CheckSecretStatuses(*decl, lookup)
			if len(statuses) == 0 || statuses[0].Resolved || statuses[0].Outcome != "secret_missing" {
				t.Fatalf("missing password statuses = %+v", statuses)
			}
		})
	}
}

func TestPostgresContractFixtureFailureDiagnostics(t *testing.T) {
	cases := []struct {
		file    string
		code    string
		path    string
		noEcho  string
		message string
	}{
		{file: "inline-password.yaml", code: DiagSecretValue, path: "source.password", noEcho: "literal-secret-value"},
		{file: "multi-statement.yaml", code: DiagInvalidValue, path: "source.extraction.query", noEcho: "DROP TABLE"},
		{file: "remote-ssl-disable.yaml", code: DiagInvalidValue, path: "source.sslMode"},
		{file: "unselected-orderby.yaml", code: DiagInvalidValue, path: "source.extraction.orderBy[0]"},
		{file: "unknown-field.yaml", code: DiagUnknownField, path: "source.extraction.sql"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			_, rep := ParseFile(filepath.Join("testdata", "postgres", "invalid", tc.file))
			if rep.Valid {
				t.Fatal("invalid fixture accepted")
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("missing diagnostic %s at %s: %+v", tc.code, tc.path, rep.Diagnostics)
			}
			if tc.noEcho != "" {
				for _, d := range rep.Diagnostics {
					if strings.Contains(d.Message, tc.noEcho) {
						t.Fatalf("diagnostic echoed rejected value %q: %+v", tc.noEcho, d)
					}
				}
			}
		})
	}
}

func TestPostgresContractFixtureCheckpointsAndSchemaCompatibility(t *testing.T) {
	decl := postgresFixtureDecl(t, "cursor.yaml")
	cfg, err := PostgresConfigFromConnector(*decl)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	schema := pgTestSchema()
	schemaFP, err := schema.Fingerprint()
	if err != nil {
		t.Fatalf("schema fingerprint: %v", err)
	}
	digest := strings.Repeat("b", 64)
	cp := PostgresCheckpoint{
		SchemaVersion:     PostgresCheckpointSchemaVersion,
		Provider:          postgresProviderName,
		Mode:              cfg.Extraction.Mode,
		SchemaFingerprint: schemaFP,
		CursorColumns:     append([]string(nil), cfg.Extraction.OrderBy...),
		CursorValues: []PostgresValue{
			{Type: PostgresTypeTimestamp, Value: "2026-12-21T08:00:00Z"},
			{Type: PostgresTypeNumber, Value: "42"},
		},
		CommittedManifestDigest: digest,
		RowCount:                2,
	}
	encoded, err := EncodePostgresCheckpoint(cp)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	wantEncoded := map[string]string{
		"provider":                "postgres",
		"schemaVersion":           "1",
		"mode":                    "cursor",
		"schemaFingerprint":       schemaFP,
		"committedManifestDigest": digest,
		"rowCount":                "2",
		"cursorColumns":           `["updated_at","id"]`,
		"cursorValues":            `[{"type":"timestamp","value":"2026-12-21T08:00:00Z"},{"type":"number","value":"42"}]`,
	}
	if !reflect.DeepEqual(encoded, wantEncoded) {
		t.Fatalf("encoded checkpoint =\n%v\nwant\n%v", encoded, wantEncoded)
	}
	decoded, err := DecodePostgresCheckpoint(encoded)
	if err != nil || !reflect.DeepEqual(decoded, cp) {
		t.Fatalf("decode = %+v err=%v", decoded, err)
	}
	if err := decoded.ValidateForConfig(cfg); err != nil {
		t.Fatalf("checkpoint config mismatch: %v", err)
	}
	if err := decoded.ValidateForSchema(schema); err != nil {
		t.Fatalf("checkpoint schema mismatch: %v", err)
	}
	if params := decoded.CursorParams(); !reflect.DeepEqual(params, cp.CursorValues) {
		t.Fatalf("cursor params = %+v", params)
	}

	// A schema evolution blocks with schema_changed and never reinterprets
	// the old cursor tuple under the new schema.
	evolved := schema
	evolved.Columns = append(append([]PostgresColumn(nil), schema.Columns...), PostgresColumn{
		Ordinal: 5, Name: "extra", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1,
	})
	var ae *AdapterError
	if err := decoded.ValidateForSchema(evolved); !errors.As(err, &ae) || ae.Code != "schema_changed" || ae.Retryable {
		t.Fatalf("schema evolution err = %v", err)
	}

	// Mode and cursor-column changes require an explicit checkpoint reset.
	modeChanged := cfg
	modeChanged.Extraction.Mode = "full"
	if err := decoded.ValidateForConfig(modeChanged); err == nil || pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("mode change err = %v", err)
	}
	orderChanged := cfg
	orderChanged.Extraction.OrderBy = []string{"id"}
	if err := decoded.ValidateForConfig(orderChanged); err == nil || pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("orderBy change err = %v", err)
	}
	corrupt := pgCPMapWithout(encoded, "provider")
	if _, err := DecodePostgresCheckpoint(corrupt); err == nil || pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("corrupt checkpoint err = %v", err)
	}

	// Full-mode fixture checkpoints carry no cursor tuple and validate against
	// the full-mode declaration.
	fullDecl := postgresFixtureDecl(t, "full.yaml")
	fullCfg, err := PostgresConfigFromConnector(*fullDecl)
	if err != nil {
		t.Fatalf("full config: %v", err)
	}
	fullCP := PostgresCheckpoint{
		SchemaVersion:           PostgresCheckpointSchemaVersion,
		Provider:                postgresProviderName,
		Mode:                    "full",
		SchemaFingerprint:       schemaFP,
		CommittedManifestDigest: digest,
		RowCount:                4,
	}
	fullEncoded, err := EncodePostgresCheckpoint(fullCP)
	if err != nil {
		t.Fatalf("encode full: %v", err)
	}
	if _, hasCursor := fullEncoded["cursorColumns"]; hasCursor {
		t.Fatalf("full checkpoint carries cursor: %v", fullEncoded)
	}
	fullDecoded, err := DecodePostgresCheckpoint(fullEncoded)
	if err != nil || !reflect.DeepEqual(fullDecoded, fullCP) {
		t.Fatalf("full decode = %+v err=%v", fullDecoded, err)
	}
	if err := fullDecoded.ValidateForConfig(fullCfg); err != nil {
		t.Fatalf("full checkpoint config mismatch: %v", err)
	}
	if err := fullDecoded.ValidateForConfig(cfg); err == nil || pgTestErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("cross-mode checkpoint err = %v", err)
	}
}
