package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func pgTestCreds(password string) Credentials {
	return Credentials{PostgresPassword: password}
}

func pgTestErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var pe *PostgresError
	if errors.As(err, &pe) {
		return pe.Code
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Code
	}
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}

func pgTestErrorRetryable(err error) bool {
	var pe *PostgresError
	if errors.As(err, &pe) {
		return pe.Retryable
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Retryable
	}
	return false
}

func pgTestConfig(host string, port int) PostgresConfig {
	return PostgresConfig{
		Host:             host,
		Port:             port,
		Database:         "analytics",
		SSLMode:          "disable",
		Username:         "reporter",
		ConnectTimeout:   2 * time.Second,
		StatementTimeout: 2 * time.Second,
		Extraction: PostgresExtraction{
			Mode:              "cursor",
			Query:             "SELECT id, updated_at, title, body FROM documents",
			OrderBy:           []string{"updated_at", "id"},
			PrimaryKey:        []string{"id"},
			PageSize:          2,
			MaxRowsPerCommit:  10,
			MaxBytesPerCommit: 1 << 20,
			OutputFormat:      "ndjson",
		},
	}
}

func pgTestColumns() []PostgresColumn {
	return []PostgresColumn{
		{Ordinal: 1, Name: "id", Type: "int4", TypeOID: 23, TypeSize: 4, TypeModifier: -1},
		{Ordinal: 2, Name: "updated_at", Type: "timestamptz", TypeOID: 1184, TypeSize: 8, TypeModifier: -1},
		{Ordinal: 3, Name: "title", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1},
		{Ordinal: 4, Name: "body", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1},
	}
}

func pgTestRows() [][]fakePGValue {
	return [][]fakePGValue{{
		fakePGText("7"),
		fakePGText("2026-12-21 10:00:00+00"),
		fakePGText("hello"),
		fakePGText("body"),
	}}
}

func pgTestValue(t *testing.T, typ PostgresValueType, raw string) PostgresValue {
	t.Helper()
	v, err := CanonicalizePostgresValue(typ, raw)
	if err != nil {
		t.Fatalf("CanonicalizePostgresValue(%s, %q): %v", typ, raw, err)
	}
	return v
}

func pgTestClient(t *testing.T, srv *fakePG, cfg PostgresConfig, creds Credentials, opts PostgresClientOptions) *PostgresClient {
	t.Helper()
	host, port := srv.addr()
	if cfg.Host == "" {
		cfg.Host = host
	}
	if cfg.Port == 0 {
		cfg.Port = port
	}
	c, err := NewPostgresClient(cfg, creds, opts)
	if err != nil {
		t.Fatalf("NewPostgresClient: %v", err)
	}
	return c
}

func pgSimpleQueries(srv *fakePG) []string {
	var out []string
	for _, ev := range srv.eventLog() {
		if ev.Kind == "simple" {
			out = append(out, ev.Query)
		}
	}
	return out
}

func TestPostgresConfigValidationConnectionStringAndEndpointSafety(t *testing.T) {
	decl := mustParse(t, postgresDeclaration)
	cfg, err := PostgresConfigFromConnector(*decl)
	if err != nil {
		t.Fatalf("PostgresConfigFromConnector: %v", err)
	}
	if cfg.Host != "db.internal" || cfg.Port != 5432 || cfg.SSLMode != "verify-full" || cfg.CACertSecretRef != "pg-ca" || cfg.Username != "reporter" {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.Extraction.Mode != "cursor" || cfg.Extraction.PageSize != 1000 || cfg.Extraction.MaxRowsPerCommit != 10000 || cfg.Extraction.MaxBytesPerCommit != 64<<20 || cfg.Extraction.OutputFormat != "ndjson" {
		t.Fatalf("extraction defaults = %+v", cfg.Extraction)
	}
	if len(cfg.Extraction.OrderBy) != 2 || cfg.Extraction.OrderBy[0] != "updated_at" || len(cfg.Extraction.PrimaryKey) != 1 {
		t.Fatalf("extraction columns = %+v", cfg.Extraction)
	}
	if cfg.ConnectTimeout != defaultPostgresConnectTimeout || cfg.StatementTimeout != 30*time.Minute {
		t.Fatalf("timeouts = %s / %s", cfg.ConnectTimeout, cfg.StatementTimeout)
	}
	if cfg.Retry.MaxAttempts != 1 || cfg.Retry.InitialBackoff != time.Second || cfg.Retry.MaxBackoff != time.Minute {
		t.Fatalf("retry defaults = %+v", cfg.Retry)
	}

	base := pgTestConfig("db.internal", 5432)
	base.SSLMode = "verify-full"
	base.CACertSecretRef = ""
	creds := pgTestCreds("pg-secret-password")

	cases := []struct {
		name    string
		mutate  func(*PostgresConfig)
		creds   Credentials
		code    string
		message string
	}{
		{name: "remote ssl disable", mutate: func(c *PostgresConfig) { c.SSLMode = "disable" }, creds: creds, code: DiagInvalidConnector},
		{name: "bad ssl mode", mutate: func(c *PostgresConfig) { c.SSLMode = "prefer" }, creds: creds, code: DiagInvalidConnector},
		{name: "forbidden metadata host", mutate: func(c *PostgresConfig) { c.Host = "169.254.169.254" }, creds: creds, code: DiagInvalidConnector},
		{name: "invalid host", mutate: func(c *PostgresConfig) { c.Host = "bad host" }, creds: creds, code: DiagInvalidConnector},
		{name: "invalid port", mutate: func(c *PostgresConfig) { c.Port = 70000 }, creds: creds, code: DiagInvalidConnector},
		{name: "missing database", mutate: func(c *PostgresConfig) { c.Database = "" }, creds: creds, code: DiagInvalidConnector},
		{name: "missing username", mutate: func(c *PostgresConfig) { c.Username = "" }, creds: creds, code: DiagInvalidConnector},
		{name: "missing password", mutate: func(c *PostgresConfig) {}, creds: Credentials{}, code: "credentials_unavailable"},
		{name: "missing ca secret", mutate: func(c *PostgresConfig) { c.CACertSecretRef = "pg-ca" }, creds: creds, code: "credentials_unavailable"},
		{name: "invalid ca pem", mutate: func(c *PostgresConfig) { c.CACertSecretRef = "pg-ca" }, creds: Credentials{PostgresPassword: "pg-secret-password", PostgresCACert: "not a pem"}, code: "credentials_unavailable"},
		{name: "not select query", mutate: func(c *PostgresConfig) { c.Extraction.Query = "DELETE FROM documents" }, creds: creds, code: DiagInvalidConnector},
		{name: "multi statement query", mutate: func(c *PostgresConfig) { c.Extraction.Query = "SELECT id FROM documents; DROP TABLE documents" }, creds: creds, code: DiagInvalidConnector},
		{name: "empty query", mutate: func(c *PostgresConfig) { c.Extraction.Query = "  " }, creds: creds, code: DiagInvalidConnector},
		{name: "bad mode", mutate: func(c *PostgresConfig) { c.Extraction.Mode = "stream" }, creds: creds, code: DiagInvalidConnector},
		{name: "cursor missing orderBy", mutate: func(c *PostgresConfig) { c.Extraction.OrderBy = nil }, creds: creds, code: DiagInvalidConnector},
		{name: "cursor missing primaryKey", mutate: func(c *PostgresConfig) { c.Extraction.PrimaryKey = nil }, creds: creds, code: DiagInvalidConnector},
		{name: "orderBy not selected", mutate: func(c *PostgresConfig) { c.Extraction.OrderBy = []string{"missing_col"} }, creds: creds, code: DiagInvalidConnector},
		{name: "bad output format", mutate: func(c *PostgresConfig) { c.Extraction.OutputFormat = "json" }, creds: creds, code: DiagInvalidConnector},
		{name: "negative page size", mutate: func(c *PostgresConfig) { c.Extraction.PageSize = -1 }, creds: creds, code: DiagInvalidConnector},
		{name: "bad overlap", mutate: func(c *PostgresConfig) { c.Extraction.Overlap = 25 * time.Hour }, creds: creds, code: DiagInvalidConnector},
		{name: "bad statement timeout", mutate: func(c *PostgresConfig) { c.StatementTimeout = -time.Second }, creds: creds, code: DiagInvalidConnector},
		{name: "bad connect timeout", mutate: func(c *PostgresConfig) { c.ConnectTimeout = 10 * time.Minute }, creds: creds, code: DiagInvalidConnector},
		{name: "bad retry backoff", mutate: func(c *PostgresConfig) {
			c.Retry = PostgresRetryPolicy{MaxAttempts: 2, InitialBackoff: 2 * time.Second, MaxBackoff: time.Second}
		}, creds: creds, code: DiagInvalidConnector},
		{name: "bad ca secret name", mutate: func(c *PostgresConfig) { c.CACertSecretRef = "../bad" }, creds: creds, code: DiagInvalidConnector},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.mutate(&cfg)
			_, err := NewPostgresClient(cfg, tc.creds, PostgresClientOptions{})
			if err == nil {
				t.Fatalf("expected error")
			}
			if code := pgTestErrorCode(err); code != tc.code {
				t.Fatalf("code = %q (%v), want %q", code, err, tc.code)
			}
			if strings.Contains(err.Error(), tc.creds.PostgresPassword) && tc.creds.PostgresPassword != "" {
				t.Fatalf("error leaked password: %v", err)
			}
			if tc.creds.PostgresCACert != "" && strings.Contains(err.Error(), tc.creds.PostgresCACert) {
				t.Fatalf("error leaked CA PEM")
			}
		})
	}

	// Loopback disable is permitted and direct caller configs default options.
	loopback := pgTestConfig("127.0.0.1", 5432)
	if err := loopback.Validate(); err != nil {
		t.Fatalf("loopback disable config rejected: %v", err)
	}
	// Full extraction permits an empty primary key but still requires orderBy.
	full := pgTestConfig("127.0.0.1", 5432)
	full.Extraction.Mode = "full"
	full.Extraction.PrimaryKey = nil
	if err := full.Validate(); err != nil {
		t.Fatalf("full config rejected: %v", err)
	}

	// Connection string construction escapes credentials and never leaks the
	// password through the redacted form.
	dsnCfg := pgTestConfig("db.internal", 5432)
	dsnCfg.SSLMode = "verify-full"
	password := "p'a ss\\word"
	dsn, err := PostgresDSN(dsnCfg, pgTestCreds(password))
	if err != nil {
		t.Fatalf("PostgresDSN: %v", err)
	}
	want := `host='db.internal' port=5432 dbname='analytics' user='reporter' password='p\'a ss\\word' sslmode='verify-full' connect_timeout=2 application_name='sandman-connector'`
	if dsn != want {
		t.Fatalf("DSN mismatch:\n got: %s\nwant: %s", dsn, want)
	}
	redacted, err := PostgresRedactedDSN(dsnCfg)
	if err != nil {
		t.Fatalf("PostgresRedactedDSN: %v", err)
	}
	if strings.Contains(redacted, password) || strings.Contains(redacted, "ss\\word") || !strings.Contains(redacted, "password='[REDACTED]'") {
		t.Fatalf("redacted DSN = %q", redacted)
	}
	c, err := NewPostgresClient(dsnCfg, pgTestCreds(password), PostgresClientOptions{})
	if err != nil {
		t.Fatalf("NewPostgresClient: %v", err)
	}
	if strings.Contains(c.RedactedDSN(), password) {
		t.Fatalf("client redacted DSN leaked password: %q", c.RedactedDSN())
	}
	if _, err := PostgresDSN(dsnCfg, Credentials{}); pgTestErrorCode(err) != "credentials_unavailable" {
		t.Fatalf("PostgresDSN missing password err = %v", err)
	}
}

func TestPostgresQueryValidation(t *testing.T) {
	valid := []string{
		"SELECT id FROM documents",
		"SELECT id FROM documents;",
		"WITH recent AS (SELECT id FROM documents) SELECT id FROM recent",
		"select 'a;b' as x from t",
		"SELECT id FROM t WHERE note = '--not a comment; drop table x'",
		"SELECT id FROM t /* ; DELETE FROM t */",
		"SELECT $$ ; drop table t $$ AS x",
		"SELECT $tag$ ; insert $tag$ AS x",
		`SELECT "delete;" FROM t`,
		"SELECT updated_at FROM documents -- trailing comment ; delete",
		`SELECT 'a\' AS x`,
		`SELECT E'it\'s; DELETE FROM t' AS x`,
	}
	for _, q := range valid {
		if err := ValidatePostgresQuery(q); err != nil {
			t.Errorf("ValidatePostgresQuery(%q) = %v, want nil", q, err)
		}
	}
	invalid := []string{
		"",
		"   ",
		";",
		"DELETE FROM documents",
		"SELECT id FROM documents; DROP TABLE documents",
		"INSERT INTO t VALUES (1)",
		"WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d",
		"SELECT id FROM t FOR UPDATE",
		"SELECT id FROM t FOR SHARE",
		"SELECT * INTO copy FROM t",
		"SELECT 'unterminated",
		"SELECT /* unterminated",
		"SELECT $x$ unterminated",
		"SELECT \"unterminated",
		"SELECT 'a\\'; DROP TABLE documents",
		"SELECT 1\x00",
		"SELECT " + strings.Repeat("a", maxQueryBytes),
	}
	for _, q := range invalid {
		err := ValidatePostgresQuery(q)
		if err == nil {
			t.Errorf("ValidatePostgresQuery(%q) succeeded, want error", q)
			continue
		}
		if code := pgTestErrorCode(err); code != DiagInvalidConnector || pgTestErrorRetryable(err) {
			t.Errorf("ValidatePostgresQuery(%q) err = %v, code %q", q, err, code)
		}
	}
}

func TestPostgresConnectionAuthModesAndSessionSafety(t *testing.T) {
	const password = "sentinel-pg-password-0001"
	for _, mode := range []string{"cleartext", "md5", "scram", "trust"} {
		t.Run(mode, func(t *testing.T) {
			srv := newFakePostgres(t, fakePGConfig{
				authMode: mode,
				username: "reporter",
				password: password,
				database: "analytics",
				columns:  pgTestColumns(),
				rows:     pgTestRows(),
			})
			client := pgTestClient(t, srv, pgTestConfig("", 0), pgTestCreds(password), PostgresClientOptions{})
			if err := client.Connect(context.Background()); err != nil {
				t.Fatalf("Connect(%s): %v", mode, err)
			}
			defer func() { _ = client.Close() }()
			res, err := client.Query(context.Background(), "SELECT id, updated_at, title, body FROM documents", nil, PostgresQueryOptions{})
			if err != nil {
				t.Fatalf("Query: %v", err)
			}
			if len(res.Rows) != 1 || res.Rows[0][0].Type != PostgresTypeNumber || res.Rows[0][0].Value != "7" || res.CommandTag != "SELECT 1" {
				t.Fatalf("result = %+v", res)
			}
			queries := pgSimpleQueries(srv)
			if len(queries) < 5 {
				t.Fatalf("session safety queries = %v", queries)
			}
			want := []string{
				"SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY",
				"SET statement_timeout = 2000",
				"SELECT rolSuper FROM pg_catalog.pg_roles WHERE rolname = current_user",
				"BEGIN TRANSACTION READ ONLY",
				"SET LOCAL TIME ZONE 'UTC'",
			}
			for i, w := range want {
				if queries[i] != w {
					t.Fatalf("setup query %d = %q, want %q (all %v)", i, queries[i], w, queries)
				}
			}
			// The password never appears in client configuration or its DSN.
			for _, ev := range srv.eventLog() {
				if ev.Kind == "startup" && strings.Contains(ev.Query, password) {
					t.Fatalf("startup leaked password")
				}
			}
			if strings.Contains(client.RedactedDSN(), password) {
				t.Fatalf("redacted DSN leaked password")
			}
		})
	}

	// Wrong passwords in every password-authenticating mode fail as
	// auth_failed without leaking the attempted secret.
	for _, mode := range []string{"cleartext", "md5", "scram"} {
		t.Run("wrong-password-"+mode, func(t *testing.T) {
			const want = "sentinel-pg-password-0002"
			srv := newFakePostgres(t, fakePGConfig{
				authMode: mode,
				username: "reporter",
				password: want,
				database: "analytics",
				columns:  pgTestColumns(),
			})
			client := pgTestClient(t, srv, pgTestConfig("", 0), pgTestCreds("wrong-"+want), PostgresClientOptions{})
			err := client.Connect(context.Background())
			if err == nil || pgTestErrorCode(err) != "auth_failed" || pgTestErrorRetryable(err) {
				t.Fatalf("Connect wrong password = %v", err)
			}
			if strings.Contains(err.Error(), want) {
				t.Fatalf("auth error leaked password: %v", err)
			}
		})
	}

	t.Run("unsupported-auth", func(t *testing.T) {
		srv := newFakePostgres(t, fakePGConfig{authMode: "unsupported", username: "reporter", password: "pw", database: "analytics"})
		client := pgTestClient(t, srv, pgTestConfig("", 0), pgTestCreds("pw"), PostgresClientOptions{})
		err := client.Connect(context.Background())
		if err == nil || pgTestErrorCode(err) != "auth_failed" || pgTestErrorRetryable(err) {
			t.Fatalf("Connect unsupported auth = %v", err)
		}
	})

	t.Run("superuser-refused", func(t *testing.T) {
		srv := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics", superuser: true})
		client := pgTestClient(t, srv, pgTestConfig("", 0), pgTestCreds("pw"), PostgresClientOptions{})
		err := client.Connect(context.Background())
		if err == nil || pgTestErrorCode(err) != "auth_failed" || pgTestErrorRetryable(err) || !strings.Contains(err.Error(), "superuser") {
			t.Fatalf("Connect superuser = %v", err)
		}
		if srv.countEvents("simple") < 3 {
			t.Fatalf("role verification query was not run: %v", pgSimpleQueries(srv))
		}
	})

	t.Run("server-error-during-role-check", func(t *testing.T) {
		srv := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics"})
		srv.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
			if ev.Kind == "simple" && strings.Contains(ev.Query, "rolSuper") {
				return &fakePGHookResult{ErrorSQLState: "42501", ErrorMessage: "permission denied for relation pg_roles"}
			}
			return nil
		})
		client := pgTestClient(t, srv, pgTestConfig("", 0), pgTestCreds("pw"), PostgresClientOptions{})
		err := client.Connect(context.Background())
		if err == nil || pgTestErrorCode(err) != "auth_failed" || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("Connect role check error = %v", err)
		}
	})
}

func TestPostgresConnectRetriesTimeoutsAndCancellation(t *testing.T) {
	// Connection refused is classified retryable with redacted details.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closedPort, _ := net.SplitHostPort(ln.Addr().String())
	_ = ln.Close()
	port := 0
	for i := 0; i < len(closedPort); i++ {
		port = port*10 + int(closedPort[i]-'0')
	}
	cfg := pgTestConfig("127.0.0.1", port)
	cfg.SSLMode = "disable"
	cfg.ConnectTimeout = 300 * time.Millisecond
	cfg.Retry.MaxAttempts = 1
	client, err := NewPostgresClient(cfg, pgTestCreds("sentinel-pg-connect"), PostgresClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	err = client.Connect(context.Background())
	if err == nil || pgTestErrorCode(err) != "source_unreachable" || !pgTestErrorRetryable(err) {
		t.Fatalf("Connect closed port = %v", err)
	}
	if strings.Contains(err.Error(), "sentinel-pg-connect") {
		t.Fatalf("connect error leaked password: %v", err)
	}

	// Retry policy retries retryable connection failures.
	srv := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics"})
	var attempts int
	srv.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
		if ev.Kind == "startup" {
			attempts++
			if attempts == 1 {
				return &fakePGHookResult{CloseConn: true}
			}
		}
		return nil
	})
	cfg = pgTestConfig("", 0)
	cfg.Retry = PostgresRetryPolicy{MaxAttempts: 2, InitialBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond}
	settings := PostgresClientOptions{Sleep: func(ctx context.Context, d time.Duration) error { return nil }}
	client = pgTestClient(t, srv, cfg, pgTestCreds("pw"), settings)
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect with retry: %v", err)
	}
	_ = client.Close()
	if attempts != 2 {
		t.Fatalf("connect attempts = %d, want 2", attempts)
	}

	// Connect timeout on a stalled server is retryable source_timeout.
	slow := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics"})
	slow.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
		if ev.Kind == "startup" {
			return &fakePGHookResult{Delay: 150 * time.Millisecond}
		}
		return nil
	})
	cfg = pgTestConfig("", 0)
	cfg.ConnectTimeout = 40 * time.Millisecond
	cfg.Retry.MaxAttempts = 1
	client = pgTestClient(t, slow, cfg, pgTestCreds("pw"), PostgresClientOptions{})
	err = client.Connect(context.Background())
	if err == nil || pgTestErrorCode(err) != "source_timeout" || !pgTestErrorRetryable(err) {
		t.Fatalf("Connect stalled = %v", err)
	}

	// Statement timeout and context cancellation during a query.
	querySlow := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics", columns: pgTestColumns(), rows: pgTestRows()})
	var queryCount int
	querySlow.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
		if ev.Kind == "execute" {
			queryCount++
			if queryCount == 1 {
				return &fakePGHookResult{Delay: 150 * time.Millisecond}
			}
		}
		return nil
	})
	cfg = pgTestConfig("", 0)
	cfg.StatementTimeout = 40 * time.Millisecond
	client = pgTestClient(t, querySlow, cfg, pgTestCreds("pw"), PostgresClientOptions{})
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = client.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{})
	if err == nil || pgTestErrorCode(err) != "source_timeout" || !pgTestErrorRetryable(err) {
		t.Fatalf("Query statement timeout = %v", err)
	}
	_ = client.Close()

	cancelSrv := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics", columns: pgTestColumns(), rows: pgTestRows()})
	cancelSrv.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
		if ev.Kind == "execute" {
			return &fakePGHookResult{Delay: 200 * time.Millisecond}
		}
		return nil
	})
	cfg = pgTestConfig("", 0)
	cfg.StatementTimeout = 2 * time.Second
	client = pgTestClient(t, cancelSrv, cfg, pgTestCreds("pw"), PostgresClientOptions{})
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err = client.Query(ctx, "SELECT id FROM documents", nil, PostgresQueryOptions{})
	if err == nil || (pgTestErrorCode(err) != "cancelled" && pgTestErrorCode(err) != "source_timeout") {
		t.Fatalf("Query cancelled = %v", err)
	}
	_ = client.Close()
}

func TestPostgresTLSModes(t *testing.T) {
	ipFixture := newFakePGTLS(t, []string{"localhost"}, []string{"127.0.0.1"})
	dnsOnlyFixture := newFakePGTLS(t, []string{"localhost"}, nil)
	otherFixture := newFakePGTLS(t, []string{"localhost"}, []string{"127.0.0.1"})

	newTLSServer := func(fx fakePGTLSFixture) *fakePG {
		cert := fx.cert
		return newFakePostgres(t, fakePGConfig{
			authMode: "cleartext",
			username: "reporter",
			password: "sentinel-pg-tls-password",
			database: "analytics",
			tlsCert:  &cert,
			columns:  pgTestColumns(),
			rows:     pgTestRows(),
		})
	}

	t.Run("verify-full-success", func(t *testing.T) {
		srv := newTLSServer(ipFixture)
		host, port := srv.addr()
		cfg := pgTestConfig(host, port)
		cfg.SSLMode = "verify-full"
		cfg.CACertSecretRef = "pg-ca"
		creds := Credentials{PostgresPassword: "sentinel-pg-tls-password", PostgresCACert: ipFixture.caPEM}
		client := pgTestClient(t, srv, cfg, creds, PostgresClientOptions{})
		if err := client.Connect(context.Background()); err != nil {
			t.Fatalf("Connect verify-full: %v", err)
		}
		defer func() { _ = client.Close() }()
		if _, err := client.IntrospectSchema(context.Background(), cfg.Extraction.Query); err != nil {
			t.Fatalf("IntrospectSchema: %v", err)
		}
	})

	t.Run("verify-full-missing-ca", func(t *testing.T) {
		srv := newTLSServer(ipFixture)
		host, port := srv.addr()
		cfg := pgTestConfig(host, port)
		cfg.SSLMode = "verify-full"
		client := pgTestClient(t, srv, cfg, Credentials{PostgresPassword: "sentinel-pg-tls-password"}, PostgresClientOptions{})
		err := client.Connect(context.Background())
		if err == nil || pgTestErrorCode(err) != "source_unreachable" || pgTestErrorRetryable(err) {
			t.Fatalf("Connect missing CA = %v", err)
		}
		if strings.Contains(err.Error(), "sentinel-pg-tls-password") {
			t.Fatalf("TLS error leaked password")
		}
	})

	t.Run("verify-full-wrong-ca", func(t *testing.T) {
		srv := newTLSServer(ipFixture)
		host, port := srv.addr()
		cfg := pgTestConfig(host, port)
		cfg.SSLMode = "verify-full"
		cfg.CACertSecretRef = "pg-ca"
		creds := Credentials{PostgresPassword: "sentinel-pg-tls-password", PostgresCACert: otherFixture.caPEM}
		client := pgTestClient(t, srv, cfg, creds, PostgresClientOptions{})
		err := client.Connect(context.Background())
		if err == nil || pgTestErrorCode(err) != "source_unreachable" || pgTestErrorRetryable(err) {
			t.Fatalf("Connect wrong CA = %v", err)
		}
	})

	t.Run("verify-full-hostname-mismatch", func(t *testing.T) {
		srv := newTLSServer(dnsOnlyFixture)
		host, port := srv.addr()
		cfg := pgTestConfig(host, port)
		cfg.SSLMode = "verify-full"
		cfg.CACertSecretRef = "pg-ca"
		creds := Credentials{PostgresPassword: "sentinel-pg-tls-password", PostgresCACert: dnsOnlyFixture.caPEM}
		client := pgTestClient(t, srv, cfg, creds, PostgresClientOptions{})
		err := client.Connect(context.Background())
		if err == nil || pgTestErrorCode(err) != "source_unreachable" || pgTestErrorRetryable(err) {
			t.Fatalf("Connect hostname mismatch = %v", err)
		}
	})

	t.Run("verify-ca-ignores-hostname", func(t *testing.T) {
		srv := newTLSServer(dnsOnlyFixture)
		host, port := srv.addr()
		cfg := pgTestConfig(host, port)
		cfg.SSLMode = "verify-ca"
		cfg.CACertSecretRef = "pg-ca"
		creds := Credentials{PostgresPassword: "sentinel-pg-tls-password", PostgresCACert: dnsOnlyFixture.caPEM}
		client := pgTestClient(t, srv, cfg, creds, PostgresClientOptions{})
		if err := client.Connect(context.Background()); err != nil {
			t.Fatalf("Connect verify-ca: %v", err)
		}
		_ = client.Close()
	})

	t.Run("require-no-ca", func(t *testing.T) {
		srv := newTLSServer(ipFixture)
		host, port := srv.addr()
		cfg := pgTestConfig(host, port)
		cfg.SSLMode = "require"
		client := pgTestClient(t, srv, cfg, Credentials{PostgresPassword: "sentinel-pg-tls-password"}, PostgresClientOptions{})
		if err := client.Connect(context.Background()); err != nil {
			t.Fatalf("Connect require: %v", err)
		}
		_ = client.Close()
	})

	t.Run("server-without-tls", func(t *testing.T) {
		srv := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics"})
		host, port := srv.addr()
		cfg := pgTestConfig(host, port)
		cfg.SSLMode = "require"
		client := pgTestClient(t, srv, cfg, Credentials{PostgresPassword: "pw"}, PostgresClientOptions{})
		err := client.Connect(context.Background())
		if err == nil || pgTestErrorCode(err) != "source_unreachable" || pgTestErrorRetryable(err) || !strings.Contains(err.Error(), "TLS") {
			t.Fatalf("Connect no TLS = %v", err)
		}
	})
}

func TestPostgresCredentialsViaSecretReferencesAndRedaction(t *testing.T) {
	const sentinel = "sentinel-postgres-password-0003"
	fx := newFakePGTLS(t, []string{"localhost"}, []string{"127.0.0.1"})
	decl := mustParse(t, postgresDeclaration)
	decl.Source.Host = "127.0.0.1"
	secrets := map[string]map[string]string{
		"pg-password": {"password": "PG" + sentinel},
		"pg-ca":       {"caCert": fx.caPEM},
	}
	lookup := secretLookupFromMap(secrets)
	creds, statuses, rerr := ResolveSecrets(*decl, lookup)
	if rerr != nil {
		t.Fatalf("ResolveSecrets: %+v", rerr)
	}
	if len(statuses) != 2 || !statuses[0].Resolved || !statuses[1].Resolved {
		t.Fatalf("statuses = %+v", statuses)
	}
	if creds.PostgresPassword != "PG"+sentinel || creds.PostgresCACert != fx.caPEM {
		t.Fatalf("resolved credentials mismatch")
	}
	if st := CheckSecretStatuses(*decl, lookup); len(st) != 2 || !st[0].Resolved || !st[1].Resolved {
		t.Fatalf("CheckSecretStatuses = %+v", st)
	}

	delete(secrets, "pg-password")
	_, _, rerr = ResolveSecrets(*decl, lookup)
	if rerr == nil || rerr.Code != "secret_missing" || strings.Contains(rerr.Message, sentinel) {
		t.Fatalf("missing secret = %+v", rerr)
	}
	secrets["pg-password"] = map[string]string{}
	_, _, rerr = ResolveSecrets(*decl, lookup)
	if rerr == nil || rerr.Code != "credentials_unavailable" {
		t.Fatalf("empty secret = %+v", rerr)
	}
	secrets["pg-password"] = map[string]string{"password": "rotated-" + sentinel}
	rotated, _, rerr := ResolveSecrets(*decl, lookup)
	if rerr != nil || rotated.PostgresPassword != "rotated-"+sentinel {
		t.Fatalf("rotated secret = %+v err=%v", rotated, rerr)
	}

	// Redaction strips resolved values, URL userinfo, and assignment shapes.
	msg := creds.Redact("failed " + creds.PostgresPassword + " postgres://user:pw@db/x password=hunter2 token=abc")
	for _, leaked := range []string{sentinel, "user:pw", "hunter2", "token=abc"} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("redaction leaked %q: %q", leaked, msg)
		}
	}

	// A failing server error message containing the secret and credential
	// shapes is redacted before returning; server detail is never surfaced.
	srv := newFakePostgres(t, fakePGConfig{
		authMode: "cleartext",
		username: "reporter",
		password: "PG" + sentinel,
		database: "analytics",
		columns:  pgTestColumns(),
	})
	srv.setConfig(func(c *fakePGConfig) {
		c.queryErrSQLState = "99999"
		c.queryErrMessage = "query failed password=hunter2 with " + "PG" + sentinel
		c.queryErrDetail = "row data detail-sentinel-0004"
	})
	host, port := srv.addr()
	cfg := pgTestConfig(host, port)
	cfg.SSLMode = "disable"
	cfg.CACertSecretRef = ""
	client := pgTestClient(t, srv, cfg, creds, PostgresClientOptions{})
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = client.Close() }()
	_, err := client.Query(context.Background(), "SELECT id, updated_at, title, body FROM documents", nil, PostgresQueryOptions{})
	if err == nil || pgTestErrorCode(err) != "source_inconsistent" {
		t.Fatalf("Query error = %v", err)
	}
	for _, leaked := range []string{sentinel, "hunter2", "detail-sentinel-0004", "row data"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("server error leaked %q: %q", leaked, err.Error())
		}
	}

	// NewPostgresClientFromConnector derives config and fails closed on
	// missing password.
	decl.Source.Port = port
	decl.Source.SSLMode = "verify-full"
	decl.Source.CACertSecretRef = "pg-ca"
	creds, _, rerr = ResolveSecrets(*decl, lookup)
	if rerr != nil {
		t.Fatal(rerr)
	}
	client2, err := NewPostgresClientFromConnector(*decl, creds, PostgresClientOptions{})
	if err != nil {
		t.Fatalf("NewPostgresClientFromConnector: %v", err)
	}
	if strings.Contains(client2.RedactedDSN(), sentinel) || strings.Contains(client2.RedactedDSN(), creds.PostgresPassword) {
		t.Fatalf("client DSN leaked password")
	}
	_ = client2.Close()
	if _, err := NewPostgresClientFromConnector(*decl, Credentials{PostgresPassword: ""}, PostgresClientOptions{}); pgTestErrorCode(err) != "credentials_unavailable" {
		t.Fatalf("missing credentials err = %v", err)
	}
}

func TestPostgresQuerySchemaAndTypedValues(t *testing.T) {
	columns := []PostgresColumn{
		{Ordinal: 1, Name: "id", Type: "int4", TypeOID: 23, TypeSize: 4, TypeModifier: -1},
		{Ordinal: 2, Name: "updated_at", Type: "timestamptz", TypeOID: 1184, TypeSize: 8, TypeModifier: -1},
		{Ordinal: 3, Name: "title", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1},
		{Ordinal: 4, Name: "active", Type: "bool", TypeOID: 16, TypeSize: 1, TypeModifier: -1},
		{Ordinal: 5, Name: "score", Type: "numeric", TypeOID: 1700, TypeSize: -1, TypeModifier: -1},
		{Ordinal: 6, Name: "payload", Type: "bytea", TypeOID: 17, TypeSize: -1, TypeModifier: -1},
		{Ordinal: 7, Name: "ratio", Type: "float8", TypeOID: 701, TypeSize: 8, TypeModifier: -1},
		{Ordinal: 8, Name: "day", Type: "date", TypeOID: 1082, TypeSize: 4, TypeModifier: -1},
	}
	rows := [][]fakePGValue{
		{
			fakePGText("007"),
			fakePGText("2026-12-21 10:00:00.123456+02"),
			fakePGText("hello"),
			fakePGText("t"),
			fakePGText("001.2300"),
			fakePGText(`\xDEADbeef`),
			fakePGText("1.50"),
			fakePGText("2026-12-21"),
		},
		{
			fakePGNull(),
			fakePGNull(),
			fakePGText(""),
			fakePGText("f"),
			fakePGNull(),
			fakePGText(`\x`),
			fakePGNull(),
			fakePGNull(),
		},
	}
	srv := newFakePostgres(t, fakePGConfig{
		authMode: "trust",
		username: "reporter",
		database: "analytics",
		columns:  columns,
		rows:     rows,
	})
	cfg := pgTestConfig("", 0)
	client := pgTestClient(t, srv, cfg, pgTestCreds("pw"), PostgresClientOptions{})
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	query := "SELECT id, updated_at, title, active, score, payload, ratio, day FROM documents WHERE id > $1 AND title = $2"
	schema, err := client.IntrospectSchema(context.Background(), query)
	if err != nil {
		t.Fatalf("IntrospectSchema: %v", err)
	}
	if len(schema.Columns) != len(columns) {
		t.Fatalf("schema columns = %+v", schema.Columns)
	}
	for i := range columns {
		if schema.Columns[i] != columns[i] {
			t.Fatalf("column %d = %+v, want %+v", i, schema.Columns[i], columns[i])
		}
	}
	fp1, err := schema.Fingerprint()
	if err != nil || len(fp1) != 64 {
		t.Fatalf("fingerprint = %q err=%v", fp1, err)
	}
	schema2, err := client.IntrospectSchema(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	fp2, _ := schema2.Fingerprint()
	if fp1 != fp2 {
		t.Fatalf("fingerprint changed for identical schema: %s vs %s", fp1, fp2)
	}
	changed := append([]PostgresColumn(nil), columns...)
	changed[2].TypeOID = 1043
	changed[2].Type = "varchar"
	srv.setConfig(func(c *fakePGConfig) { c.columns = changed })
	schema3, err := client.IntrospectSchema(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	fp3, _ := schema3.Fingerprint()
	if fp3 == fp1 {
		t.Fatal("fingerprint did not change when column type changed")
	}
	srv.setConfig(func(c *fakePGConfig) { c.columns = columns })

	params := []PostgresValue{
		pgTestValue(t, PostgresTypeNumber, "42"),
		pgTestValue(t, PostgresTypeText, "a'b"),
	}
	res, err := client.Query(context.Background(), query, params, PostgresQueryOptions{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(res.Rows) != 2 {
		t.Fatalf("rows = %+v", res.Rows)
	}
	wantRow := []PostgresValue{
		{Type: PostgresTypeNumber, Value: "7"},
		{Type: PostgresTypeTimestamp, Value: "2026-12-21T08:00:00.123456Z"},
		{Type: PostgresTypeText, Value: "hello"},
		{Type: PostgresTypeBoolean, Value: "true"},
		{Type: PostgresTypeNumber, Value: "1.23"},
		{Type: PostgresTypeBytes, Value: "deadbeef"},
		{Type: PostgresTypeNumber, Value: "1.5"},
		{Type: PostgresTypeDate, Value: "2026-12-21"},
	}
	for i := range wantRow {
		if res.Rows[0][i] != wantRow[i] {
			t.Fatalf("row 0 col %d = %+v, want %+v", i, res.Rows[0][i], wantRow[i])
		}
	}
	wantNull := []PostgresValue{
		PostgresNullValue(),
		PostgresNullValue(),
		{Type: PostgresTypeText, Value: ""},
		{Type: PostgresTypeBoolean, Value: "false"},
		PostgresNullValue(),
		{Type: PostgresTypeBytes, Value: ""},
		PostgresNullValue(),
		PostgresNullValue(),
	}
	for i := range wantNull {
		if res.Rows[1][i] != wantNull[i] {
			t.Fatalf("row 1 col %d = %+v, want %+v", i, res.Rows[1][i], wantNull[i])
		}
	}

	// Bind parameters are sent through the protocol, never interpolated.
	foundBind := false
	for _, ev := range srv.eventLog() {
		if ev.Kind == "bind" {
			foundBind = true
			if ev.Query != query {
				t.Fatalf("bind query = %q, want %q", ev.Query, query)
			}
			if len(ev.Params) != 2 || ev.Params[0].Null || string(ev.Params[0].Data) != "42" || string(ev.Params[1].Data) != "a'b" {
				t.Fatalf("bound params = %+v", ev.Params)
			}
		}
	}
	if !foundBind {
		t.Fatal("no bind event recorded")
	}

	// Typed parameters including null, timestamp, date, and bytes.
	paramQuery := "SELECT id FROM documents WHERE id > $1 AND title = $2 AND updated_at > $3 AND day = $4 AND payload = $5 AND active = $6"
	params = []PostgresValue{
		PostgresNullValue(),
		pgTestValue(t, PostgresTypeBoolean, "false"),
		pgTestValue(t, PostgresTypeTimestamp, "2026-12-21T08:00:00Z"),
		pgTestValue(t, PostgresTypeDate, "2026-12-21"),
		pgTestValue(t, PostgresTypeBytes, "deadbeef"),
		pgTestValue(t, PostgresTypeNumber, "001.2300"),
	}
	if _, err := client.Query(context.Background(), paramQuery, params, PostgresQueryOptions{}); err != nil {
		t.Fatalf("Query typed params: %v", err)
	}
	var lastBind []fakePGParam
	for _, ev := range srv.eventLog() {
		if ev.Kind == "bind" {
			lastBind = ev.Params
		}
	}
	if len(lastBind) != 6 || !lastBind[0].Null || string(lastBind[1].Data) != "false" || string(lastBind[2].Data) != "2026-12-21T08:00:00Z" || string(lastBind[3].Data) != "2026-12-21" || string(lastBind[4].Data) != `\xdeadbeef` || string(lastBind[5].Data) != "1.23" {
		t.Fatalf("typed bound params = %+v", lastBind)
	}

	// Non-canonical or invalid parameters fail before any network request.
	before := len(srv.eventLog())
	_, err = client.Query(context.Background(), query, []PostgresValue{{Type: PostgresTypeNumber, Value: "01"}}, PostgresQueryOptions{})
	if err == nil || pgTestErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("non-canonical param err = %v", err)
	}
	if len(srv.eventLog()) != before {
		t.Fatal("invalid parameter reached the network")
	}

	// Bounds are enforced without publishing partial rows; exceeding a bound
	// closes the connection to abort the server-side query.
	bounded := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics", columns: columns, rows: rows})
	cfg = pgTestConfig("", 0)
	client2 := pgTestClient(t, bounded, cfg, pgTestCreds("pw"), PostgresClientOptions{})
	if err := client2.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = client2.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{MaxRows: 1})
	if err == nil || pgTestErrorCode(err) != "bounds_exceeded" || pgTestErrorRetryable(err) {
		t.Fatalf("maxRows err = %v", err)
	}
	if _, err := client2.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{}); err == nil || pgTestErrorCode(err) != "source_unreachable" {
		t.Fatalf("query after bounds close = %v", err)
	}

	byteBounded := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics", columns: columns, rows: rows})
	client3 := pgTestClient(t, byteBounded, pgTestConfig("", 0), pgTestCreds("pw"), PostgresClientOptions{})
	if err := client3.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = client3.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{MaxBytes: 8})
	if err == nil || pgTestErrorCode(err) != "bounds_exceeded" || pgTestErrorRetryable(err) {
		t.Fatalf("maxBytes err = %v", err)
	}

	// Malformed typed values fail safely as source_inconsistent.
	bad := newFakePostgres(t, fakePGConfig{
		authMode: "trust", username: "reporter", database: "analytics",
		columns: []PostgresColumn{{Ordinal: 1, Name: "id", Type: "int4", TypeOID: 23, TypeSize: 4, TypeModifier: -1}},
		rows:    [][]fakePGValue{{fakePGText("not-a-number")}},
	})
	client4 := pgTestClient(t, bad, pgTestConfig("", 0), pgTestCreds("pw"), PostgresClientOptions{})
	if err := client4.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = client4.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{})
	if err == nil || pgTestErrorCode(err) != "source_inconsistent" {
		t.Fatalf("malformed row err = %v", err)
	}

	// Calling before Connect or after Close returns a classified failure.
	notConnected, err := NewPostgresClient(pgTestConfig("127.0.0.1", 5432), pgTestCreds("pw"), PostgresClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := notConnected.Query(context.Background(), "SELECT 1", nil, PostgresQueryOptions{}); err == nil || pgTestErrorCode(err) != "source_unreachable" {
		t.Fatalf("query before connect = %v", err)
	}
	if _, err := notConnected.IntrospectSchema(context.Background(), "SELECT 1"); err == nil || pgTestErrorCode(err) != "source_unreachable" {
		t.Fatalf("schema before connect = %v", err)
	}
	if err := notConnected.Close(); err != nil {
		t.Fatalf("Close before connect: %v", err)
	}
	if err := notConnected.Connect(context.Background()); err == nil || pgTestErrorCode(err) != "source_unreachable" {
		t.Fatalf("connect after close = %v", err)
	}
}

func TestPostgresFailureClassificationRecoveryAndRedaction(t *testing.T) {
	const sentinel = "sentinel-pg-failure-password"
	srv := newFakePostgres(t, fakePGConfig{
		authMode: "trust",
		username: "reporter",
		database: "analytics",
		columns:  pgTestColumns(),
		rows:     pgTestRows(),
	})
	client := pgTestClient(t, srv, pgTestConfig("", 0), pgTestCreds(sentinel), PostgresClientOptions{})
	if err := client.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	cases := []struct {
		sqlstate  string
		code      string
		retryable bool
	}{
		{"28000", "auth_failed", false},
		{"28P01", "auth_failed", false},
		{"42501", "auth_failed", false},
		{"3D000", DiagInvalidConnector, false},
		{"25006", DiagInvalidConnector, false},
		{"42601", DiagInvalidConnector, false},
		{"42P01", "schema_changed", false},
		{"42703", "schema_changed", false},
		{"42804", "schema_changed", false},
		{"57014", "source_timeout", true},
		{"40001", "source_inconsistent", true},
		{"55P03", "source_inconsistent", true},
		{"08006", "source_unreachable", true},
		{"53300", "source_unreachable", true},
		{"22012", "source_inconsistent", false},
		{"99999", "source_inconsistent", false},
	}
	for _, tc := range cases {
		t.Run(tc.sqlstate, func(t *testing.T) {
			srv.setConfig(func(c *fakePGConfig) {
				c.queryErrSQLState = tc.sqlstate
				c.queryErrMessage = "server failure password=hunter2 " + sentinel
				c.queryErrDetail = "detail-" + sentinel
			})
			_, err := client.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{})
			if err == nil {
				t.Fatalf("expected error for %s", tc.sqlstate)
			}
			if code := pgTestErrorCode(err); code != tc.code {
				t.Fatalf("code = %q, want %q (err %v)", code, tc.code, err)
			}
			if got := pgTestErrorRetryable(err); got != tc.retryable {
				t.Fatalf("retryable = %v, want %v (err %v)", got, tc.retryable, err)
			}
			var pe *PostgresError
			if !errors.As(err, &pe) || pe.SQLState != tc.sqlstate {
				t.Fatalf("SQLState = %+v, want %q", err, tc.sqlstate)
			}
			for _, leaked := range []string{sentinel, "hunter2", "detail-"} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("error leaked %q: %v", leaked, err)
				}
			}
		})
	}

	// After each SQL error the aborted read-only transaction is rolled back
	// and re-established on the same connection when the next attempt runs.
	srv.setConfig(func(c *fakePGConfig) {
		c.queryErrSQLState = ""
		c.queryErrMessage = ""
		c.queryErrDetail = ""
	})
	res, err := client.Query(context.Background(), "SELECT id, updated_at, title, body FROM documents", nil, PostgresQueryOptions{})
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("recovered query = %+v err=%v", res, err)
	}

	// A server that signals a ReadyForQuery outside the transaction is
	// refused rather than silently issuing statements outside read-only mode.
	lossSrv := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics", columns: pgTestColumns(), rows: pgTestRows()})
	lossSrv.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
		if ev.Kind == "sync" && ev.Query != "" && ev.Query != "ROLLBACK" {
			// Only override the first user sync once; use a marker on the
			// connection's parsed query to distinguish setup simple queries.
			return &fakePGHookResult{ReadyStatus: 'I'}
		}
		return nil
	})
	lossClient := pgTestClient(t, lossSrv, pgTestConfig("", 0), pgTestCreds("pw"), PostgresClientOptions{})
	if err := lossClient.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = lossClient.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{})
	if err == nil || pgTestErrorCode(err) != "source_inconsistent" {
		t.Fatalf("transaction loss err = %v", err)
	}
	lossSrv.setHook(nil)
	if _, err := lossClient.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{}); err != nil {
		t.Fatalf("query after transaction loss recovery: %v", err)
	}

	// A dropped connection mid-query is retryable source_unreachable and the
	// client reports not-connected afterwards.
	dropSrv := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics", columns: pgTestColumns(), rows: pgTestRows()})
	dropSrv.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
		if ev.Kind == "execute" {
			return &fakePGHookResult{CloseConn: true}
		}
		return nil
	})
	dropClient := pgTestClient(t, dropSrv, pgTestConfig("", 0), pgTestCreds("pw"), PostgresClientOptions{})
	if err := dropClient.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = dropClient.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{})
	if err == nil || pgTestErrorCode(err) != "source_unreachable" || !pgTestErrorRetryable(err) {
		t.Fatalf("dropped connection err = %v", err)
	}
	if _, err := dropClient.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{}); err == nil || pgTestErrorCode(err) != "source_unreachable" {
		t.Fatalf("query after drop = %v", err)
	}

	// A malformed protocol frame fails safely as source_inconsistent without
	// panicking or leaving the client usable.
	badFrameSrv := newFakePostgres(t, fakePGConfig{authMode: "trust", username: "reporter", database: "analytics", columns: pgTestColumns()})
	badFrameSrv.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
		if ev.Kind == "execute" {
			return &fakePGHookResult{RawThenClose: []byte{'T', 0, 0, 0, 1}}
		}
		return nil
	})
	badFrameClient := pgTestClient(t, badFrameSrv, pgTestConfig("", 0), pgTestCreds("pw"), PostgresClientOptions{})
	if err := badFrameClient.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = badFrameClient.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{})
	if err == nil || pgTestErrorCode(err) != "source_inconsistent" || !pgTestErrorRetryable(err) {
		t.Fatalf("malformed frame err = %v", err)
	}
	if _, err := badFrameClient.Query(context.Background(), "SELECT id FROM documents", nil, PostgresQueryOptions{}); err == nil || pgTestErrorCode(err) != "source_unreachable" {
		t.Fatalf("query after malformed frame = %v", err)
	}
}

func TestPostgresValueCanonicalization(t *testing.T) {
	numbers := map[string]string{
		"0":         "0",
		"-0":        "0",
		"000":       "0",
		"001.2300":  "1.23",
		"1000":      "1000",
		"1.2300e2":  "123",
		"1e3":       "1000",
		"1e-3":      "0.001",
		"-0.00100":  "-0.001",
		"+42":       "42",
		"infinity":  "Infinity",
		"-infinity": "-Infinity",
		"NaN":       "NaN",
	}
	for in, want := range numbers {
		got, err := CanonicalizePostgresValue(PostgresTypeNumber, in)
		if err != nil || got.Value != want {
			t.Errorf("number %q = %+v err=%v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "abc", "1.2.3", "1e", "--1", "1,000"} {
		if _, err := CanonicalizePostgresValue(PostgresTypeNumber, bad); err == nil {
			t.Errorf("number %q unexpectedly canonicalized", bad)
		}
	}
	timestamps := map[string]string{
		"2026-12-21 10:00:00+02":           "2026-12-21T08:00:00Z",
		"2026-12-21 10:00:00.123456+0200":  "2026-12-21T08:00:00.123456Z",
		"2026-12-21 10:00:00":              "2026-12-21T10:00:00Z",
		"2026-12-21T10:00:00.500Z":         "2026-12-21T10:00:00.5Z",
		"2026-12-21 10:00:00.000000+00:00": "2026-12-21T10:00:00Z",
		"2026-12-21 00:30:00-05:30":        "2026-12-21T06:00:00Z",
	}
	for in, want := range timestamps {
		got, err := CanonicalizePostgresValue(PostgresTypeTimestamp, in)
		if err != nil || got.Value != want {
			t.Errorf("timestamp %q = %+v err=%v, want %q", in, got, err, want)
		}
	}
	if _, err := CanonicalizePostgresValue(PostgresTypeTimestamp, "not-a-time"); err == nil {
		t.Error("invalid timestamp accepted")
	}
	if got, err := CanonicalizePostgresValue(PostgresTypeDate, "2026-12-21"); err != nil || got.Value != "2026-12-21" {
		t.Errorf("date = %+v err=%v", got, err)
	}
	if _, err := CanonicalizePostgresValue(PostgresTypeDate, "2026-13-40"); err == nil {
		t.Error("invalid date accepted")
	}
	if got, err := CanonicalizePostgresValue(PostgresTypeBytes, `\xDEADbeef`); err != nil || got.Value != "deadbeef" {
		t.Errorf("bytes = %+v err=%v", got, err)
	}
	if got, err := CanonicalizePostgresValue(PostgresTypeBytes, "00ff"); err != nil || got.Value != "00ff" {
		t.Errorf("bytes hex = %+v err=%v", got, err)
	}
	if _, err := CanonicalizePostgresValue(PostgresTypeBytes, "abc"); err == nil {
		t.Error("odd hex bytes accepted")
	}
	if got, err := CanonicalizePostgresValue(PostgresTypeBoolean, "t"); err != nil || got.Value != "true" {
		t.Errorf("boolean = %+v err=%v", got, err)
	}
	if _, err := CanonicalizePostgresValue(PostgresTypeBoolean, "maybe"); err == nil {
		t.Error("invalid boolean accepted")
	}
	if _, err := CanonicalizePostgresValue(PostgresTypeNull, "x"); err == nil {
		t.Error("non-empty null accepted")
	}
	if got, err := CanonicalizePostgresValue(PostgresTypeText, "héllo"); err != nil || got.Value != "héllo" {
		t.Errorf("text = %+v err=%v", got, err)
	}
	if _, err := CanonicalizePostgresValue(PostgresTypeText, string([]byte{0xff})); err == nil {
		t.Error("invalid UTF-8 text accepted")
	}
	if _, err := CanonicalizePostgresValue(PostgresValueType("bogus"), "x"); err == nil {
		t.Error("unknown value type accepted")
	}
	if err := ValidatePostgresValue(PostgresValue{Type: PostgresTypeNumber, Value: "01"}); err == nil {
		t.Error("non-canonical value validated")
	}
	if err := ValidatePostgresValue(pgTestValue(t, PostgresTypeNumber, "1.23")); err != nil {
		t.Errorf("canonical value rejected: %v", err)
	}
}

func TestPostgresSCRAMKnownVector(t *testing.T) {
	salt, err := decodeBase64ForTest("W22ZaJ0SNY7soEsUEjb6gQ==")
	if err != nil {
		t.Fatal(err)
	}
	salted := pbkdf2SHA256([]byte("pencil"), salt, 4096)
	if got := hex.EncodeToString(salted); got != "c4a49510323ab4f952cac1fa99441939e78ea74d6be81ddf7096e87513dc615d" {
		t.Fatalf("PBKDF2 salted password = %s", got)
	}
	clientKey := hmacSHA256Bytes(salted, []byte("Client Key"))
	if got := hex.EncodeToString(clientKey); got != "a60fc923d67e8644a92d16b96eda5ef4656b0c725c484374be25535576996e8b" {
		t.Fatalf("SCRAM client key = %s", got)
	}
	stored := sha256.Sum256(clientKey)
	if got := hex.EncodeToString(stored[:]); got != "586e5df283e6dceb5c3e791d8b8528ec191e664045ce971792e2e6b5bb13e2a6" {
		t.Fatalf("SCRAM stored key = %s", got)
	}
	serverKey := hmacSHA256Bytes(salted, []byte("Server Key"))
	if got := hex.EncodeToString(serverKey); got != "c1f3cbc1c13a9d35a14c0990eed97629ea225863e566a4314ab99f3f00e5d9d5" {
		t.Fatalf("SCRAM server key = %s", got)
	}
}

func decodeBase64ForTest(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(s)
}
