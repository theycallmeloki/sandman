package connectors

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sandman/client"
)

// PostgreSQL source client implementing ADR 0008 sections 3, 6, 9 and 10:
// connection construction with secret-referenced credentials, TLS modes,
// read-only transaction/session safety, bounded connect/statement timeouts,
// single-statement read-only query validation, schema introspection, typed
// query values/parameters, and classified/redacted failure handling. The
// client speaks PostgreSQL protocol 3.0 directly (no external driver) so the
// daemon stays dependency-free and the fake pgwire test server exercises the
// same framing real servers use.

const (
	postgresProviderName = "postgres"

	defaultPostgresPort            = 5432
	defaultPostgresConnectTimeout  = 10 * time.Second
	defaultPostgresStatementLimit  = 30 * time.Second
	maxPostgresConnectTimeout      = 5 * time.Minute
	defaultPostgresPageSize        = 1000
	defaultPostgresMaxRowsCommit   = 10000
	defaultPostgresMaxBytesCommit  = int64(64 << 20)
	postgresApplicationName        = "sandman-connector"
	maxPostgresOrderByCols         = 4
	maxPostgresPrimaryKeyCols      = 32
	maxPostgresBindParams          = 256
	maxPostgresControlMessageBytes = int64(16 << 20)
	maxPostgresRowMessageBytes     = int64(256 << 20)
	maxPostgresValueLength         = 4096
	maxPostgresServerMessageLen    = 512
	postgresSSLRequestCode         = 80877103
	postgresProtocolVersion        = 196608
)

// PostgresRetryPolicy bounds connection retries within one client attempt.
type PostgresRetryPolicy struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// PostgresExtraction is the normalized, non-secret extraction configuration.
type PostgresExtraction struct {
	Mode              string // cursor | full
	Query             string
	OrderBy           []string
	PrimaryKey        []string
	Overlap           time.Duration
	PageSize          int
	MaxRowsPerCommit  int
	MaxBytesPerCommit int64
	OutputFormat      string // ndjson in v1
}

// PostgresConfig is the validated, non-secret source configuration for one
// PostgreSQL connector. Credentials are supplied separately as resolved
// attempt credentials and are never stored on PostgresConfig.
type PostgresConfig struct {
	Host             string
	Port             int
	Database         string
	SSLMode          string // disable | require | verify-ca | verify-full
	CACertSecretRef  string
	Username         string
	Extraction       PostgresExtraction
	ConnectTimeout   time.Duration
	StatementTimeout time.Duration
	Retry            PostgresRetryPolicy
}

func postgresConfigError(message string) *PostgresError {
	return &PostgresError{Code: DiagInvalidConnector, Message: message, Retryable: false}
}

// PostgresConfigFromConnector derives and validates a PostgresConfig from a
// connector declaration, applying the schema defaults for omitted fields.
func PostgresConfigFromConnector(decl client.Connector) (PostgresConfig, error) {
	if decl.Source.Type != postgresProviderName {
		return PostgresConfig{}, postgresConfigError(fmt.Sprintf("connector source type %q is not postgres", decl.Source.Type))
	}
	src := decl.Source
	if src.Extraction == nil {
		return PostgresConfig{}, postgresConfigError("source.extraction is required")
	}
	cfg := PostgresConfig{
		Host:             src.Host,
		Port:             src.Port,
		Database:         src.Database,
		SSLMode:          src.SSLMode,
		CACertSecretRef:  src.CACertSecretRef,
		Username:         src.Username,
		ConnectTimeout:   defaultPostgresConnectTimeout,
		StatementTimeout: defaultPostgresStatementLimit,
		Retry: PostgresRetryPolicy{
			MaxAttempts:    1,
			InitialBackoff: time.Second,
			MaxBackoff:     time.Minute,
		},
		Extraction: PostgresExtraction{
			Mode:              src.Extraction.Mode,
			Query:             src.Extraction.Query,
			OrderBy:           append([]string(nil), src.Extraction.OrderBy...),
			PrimaryKey:        append([]string(nil), src.Extraction.PrimaryKey...),
			PageSize:          src.Extraction.PageSize,
			MaxRowsPerCommit:  src.Extraction.MaxRowsPerCommit,
			MaxBytesPerCommit: src.Extraction.MaxBytesPerCommit,
			OutputFormat:      src.Extraction.OutputFormat,
		},
	}
	if src.Extraction.Overlap != "" {
		d, err := time.ParseDuration(src.Extraction.Overlap)
		if err != nil {
			return PostgresConfig{}, postgresConfigError(fmt.Sprintf("overlap %q must be a duration between 0s and 24h", src.Extraction.Overlap))
		}
		cfg.Extraction.Overlap = d
	}
	if decl.Policy != nil {
		if decl.Policy.Timeout != "" {
			d, err := time.ParseDuration(decl.Policy.Timeout)
			if err != nil || d <= 0 || d > maxRunTimeout {
				return PostgresConfig{}, postgresConfigError("policy.timeout must be positive and at most 24h")
			}
			cfg.StatementTimeout = d
			if d < cfg.ConnectTimeout {
				cfg.ConnectTimeout = d
			}
		}
		if decl.Policy.Retry.MaxAttempts > 0 {
			cfg.Retry.MaxAttempts = decl.Policy.Retry.MaxAttempts
		}
		if decl.Policy.Retry.InitialBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.InitialBackoff)
			if err != nil || d <= 0 {
				return PostgresConfig{}, postgresConfigError("policy.retry.initialBackoff must be a positive duration")
			}
			cfg.Retry.InitialBackoff = d
		}
		if decl.Policy.Retry.MaxBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.MaxBackoff)
			if err != nil || d <= 0 {
				return PostgresConfig{}, postgresConfigError("policy.retry.maxBackoff must be a positive duration")
			}
			cfg.Retry.MaxBackoff = d
		}
	}
	return normalizePostgresConfig(cfg)
}

// Validate normalizes defaults on a copy and validates the configuration.
func (c PostgresConfig) Validate() error {
	_, err := normalizePostgresConfig(c)
	return err
}

func normalizePostgresConfig(cfg PostgresConfig) (PostgresConfig, error) {
	if cfg.Port == 0 {
		cfg.Port = defaultPostgresPort
	}
	if cfg.SSLMode == "" {
		cfg.SSLMode = "require"
	}
	ex := cfg.Extraction
	if ex.Mode == "" {
		ex.Mode = "cursor"
	}
	ex.Query = strings.TrimSpace(ex.Query)
	ex.OrderBy = append([]string(nil), ex.OrderBy...)
	ex.PrimaryKey = append([]string(nil), ex.PrimaryKey...)
	if ex.PageSize == 0 {
		ex.PageSize = defaultPostgresPageSize
	}
	if ex.MaxRowsPerCommit == 0 {
		ex.MaxRowsPerCommit = defaultPostgresMaxRowsCommit
	}
	if ex.MaxBytesPerCommit == 0 {
		ex.MaxBytesPerCommit = defaultPostgresMaxBytesCommit
	}
	if ex.OutputFormat == "" {
		ex.OutputFormat = "ndjson"
	}
	cfg.Extraction = ex
	if cfg.ConnectTimeout == 0 {
		cfg.ConnectTimeout = defaultPostgresConnectTimeout
	}
	if cfg.StatementTimeout == 0 {
		cfg.StatementTimeout = defaultPostgresStatementLimit
	}
	if cfg.Retry.MaxAttempts == 0 {
		cfg.Retry.MaxAttempts = 1
	}
	if cfg.Retry.InitialBackoff == 0 {
		cfg.Retry.InitialBackoff = time.Second
	}
	if cfg.Retry.MaxBackoff == 0 {
		cfg.Retry.MaxBackoff = time.Minute
	}
	if err := cfg.validateNormalized(); err != nil {
		return PostgresConfig{}, err
	}
	return cfg, nil
}

func (c PostgresConfig) validateNormalized() error {
	if c.Host == "" {
		return postgresConfigError("source.host is required")
	}
	if len(c.Host) > maxPathLength || strings.ContainsAny(c.Host, " \t\r\n/\\@\x00") {
		return postgresConfigError(fmt.Sprintf("invalid host %q", c.Host))
	}
	if isForbiddenHost(c.Host) {
		return postgresConfigError(fmt.Sprintf("host %q is a link-local/cloud metadata address and is refused", c.Host))
	}
	if net.ParseIP(c.Host) == nil && !hostnameRE.MatchString(c.Host) {
		return postgresConfigError(fmt.Sprintf("invalid host %q", c.Host))
	}
	if c.Port < 1 || c.Port > 65535 {
		return postgresConfigError(fmt.Sprintf("port %d is outside 1..65535", c.Port))
	}
	if c.Database == "" {
		return postgresConfigError("source.database is required")
	}
	if len(c.Database) > maxPathLength || strings.ContainsAny(c.Database, "\x00\r\n") {
		return postgresConfigError("invalid database name")
	}
	if c.Username == "" {
		return postgresConfigError("source.username is required")
	}
	if len(c.Username) > maxPathLength || strings.ContainsAny(c.Username, "\x00\r\n") {
		return postgresConfigError("invalid username")
	}
	switch c.SSLMode {
	case "disable":
		if !isLoopbackHost(c.Host) && c.Host != "localhost" {
			return postgresConfigError("sslMode: disable is permitted only for loopback hosts")
		}
	case "require", "verify-ca", "verify-full":
	default:
		return postgresConfigError(fmt.Sprintf("invalid sslMode %q; allowed: disable, require, verify-ca, verify-full", c.SSLMode))
	}
	dc := &diagCollector{}
	validateOptionalSecretName(c.CACertSecretRef, "source.caCertSecretRef", dc)
	if !dc.valid() {
		return postgresConfigError(dc.lines[0].Message)
	}

	ex := c.Extraction
	if ex.Mode != "cursor" && ex.Mode != "full" {
		return postgresConfigError(fmt.Sprintf("invalid extraction mode %q; allowed: cursor, full", ex.Mode))
	}
	if err := ValidatePostgresQuery(ex.Query); err != nil {
		return err
	}
	dc = &diagCollector{}
	validateIdentList(ex.OrderBy, "source.extraction.orderBy", 1, maxPostgresOrderByCols, true, dc)
	if ex.Mode == "cursor" {
		validateIdentList(ex.PrimaryKey, "source.extraction.primaryKey", 1, maxPostgresPrimaryKeyCols, true, dc)
	} else {
		validateIdentList(ex.PrimaryKey, "source.extraction.primaryKey", 0, maxPostgresPrimaryKeyCols, false, dc)
	}
	validateSelectedColumns(ex.Query, ex.OrderBy, "source.extraction.orderBy", dc)
	validateSelectedColumns(ex.Query, ex.PrimaryKey, "source.extraction.primaryKey", dc)
	if !dc.valid() {
		return postgresConfigError(dc.lines[0].Message)
	}
	if ex.Overlap < 0 || ex.Overlap > maxOverlap {
		return postgresConfigError("overlap must be between 0s and 24h")
	}
	if ex.PageSize < 1 || ex.PageSize > HardMaxObjects {
		return postgresConfigError(fmt.Sprintf("pageSize must be between 1 and %d", HardMaxObjects))
	}
	if ex.MaxRowsPerCommit < 1 || ex.MaxRowsPerCommit > HardMaxObjects {
		return postgresConfigError(fmt.Sprintf("maxRowsPerCommit must be between 1 and %d", HardMaxObjects))
	}
	if ex.MaxBytesPerCommit < 1 || ex.MaxBytesPerCommit > HardMaxBytes {
		return postgresConfigError(fmt.Sprintf("maxBytesPerCommit must be between 1 and %d", int64(HardMaxBytes)))
	}
	if ex.OutputFormat != "ndjson" {
		return postgresConfigError(fmt.Sprintf("outputFormat must be \"ndjson\" in v1, got %q", ex.OutputFormat))
	}
	if c.ConnectTimeout <= 0 || c.ConnectTimeout > maxPostgresConnectTimeout {
		return postgresConfigError("connect timeout must be positive and at most 5m")
	}
	if c.StatementTimeout <= 0 || c.StatementTimeout > maxRunTimeout {
		return postgresConfigError("statement timeout must be positive and at most 24h")
	}
	if c.Retry.MaxAttempts < 0 || c.Retry.MaxAttempts > 10 {
		return postgresConfigError(fmt.Sprintf("retry.maxAttempts must be between 1 and 10, got %d", c.Retry.MaxAttempts))
	}
	if c.Retry.InitialBackoff < 0 || c.Retry.MaxBackoff < 0 {
		return postgresConfigError("retry backoff durations must be positive")
	}
	if c.Retry.InitialBackoff > 0 && c.Retry.MaxBackoff > 0 && c.Retry.InitialBackoff > c.Retry.MaxBackoff {
		return postgresConfigError("retry.initialBackoff must be <= retry.maxBackoff")
	}
	return nil
}

// PostgresDSN builds a libpq keyword/value connection string from config and
// resolved credentials. Callers must never log the result; use
// PostgresRedactedDSN / Client.RedactedDSN for diagnostics.
func PostgresDSN(cfg PostgresConfig, creds Credentials) (string, error) {
	normalized, err := normalizePostgresConfig(cfg)
	if err != nil {
		return "", err
	}
	if creds.PostgresPassword == "" {
		return "", &PostgresError{Code: "credentials_unavailable", Message: "PostgreSQL password is required", Retryable: false}
	}
	return buildPostgresDSN(normalized, creds.PostgresPassword), nil
}

// PostgresRedactedDSN returns a connection string with the password redacted.
func PostgresRedactedDSN(cfg PostgresConfig) (string, error) {
	normalized, err := normalizePostgresConfig(cfg)
	if err != nil {
		return "", err
	}
	return buildPostgresDSN(normalized, "[REDACTED]"), nil
}

func buildPostgresDSN(cfg PostgresConfig, password string) string {
	parts := []string{
		"host=" + quotePostgresDSNValue(cfg.Host),
		"port=" + strconv.Itoa(cfg.Port),
		"dbname=" + quotePostgresDSNValue(cfg.Database),
		"user=" + quotePostgresDSNValue(cfg.Username),
		"password=" + quotePostgresDSNValue(password),
		"sslmode=" + quotePostgresDSNValue(cfg.SSLMode),
		"connect_timeout=" + strconv.Itoa(postgresTimeoutSeconds(cfg.ConnectTimeout)),
		"application_name=" + quotePostgresDSNValue(postgresApplicationName),
	}
	return strings.Join(parts, " ")
}

func postgresTimeoutSeconds(d time.Duration) int {
	secs := int((d + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return secs
}

func quotePostgresDSNValue(v string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range v {
		if r == '\\' || r == '\'' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
	return b.String()
}

// PostgresError is a classified PostgreSQL client failure. Code matches the
// ADR 0008 error vocabulary; Message is redacted and never contains
// credentials, connection strings, or result rows.
type PostgresError struct {
	Code      string
	Message   string
	Retryable bool
	SQLState  string
	Severity  string
}

func (e *PostgresError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// AdapterError converts the classified failure for the shared adapter
// boundary.
func (e *PostgresError) AdapterError() *AdapterError {
	if e == nil {
		return nil
	}
	return &AdapterError{Code: e.Code, Message: e.Message, Retryable: e.Retryable}
}

// Unwrap exposes the shared AdapterError classification to the service.
func (e *PostgresError) Unwrap() error { return e.AdapterError() }

// PostgresClientOptions supplies testable transport/time dependencies. Zero
// values use the wall clock, real crypto random, and a standard TCP dialer.
type PostgresClientOptions struct {
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	Now         func() time.Time
	Sleep       func(ctx context.Context, d time.Duration) error
	Random      io.Reader
}

// PostgresClient is a single-connection PostgreSQL source client bound to one
// connector configuration and one attempt's resolved credentials. It performs
// only read-only work inside a read-only transaction; concurrent calls are
// serialized.
type PostgresClient struct {
	cfg     PostgresConfig
	creds   Credentials
	opts    PostgresClientOptions
	caRoots *x509.CertPool

	mu           sync.Mutex
	conn         net.Conn
	reader       *bufio.Reader
	connected    bool
	closed       bool
	txActive     bool
	txAborted    bool
	serverParams map[string]string
	backendPID   uint32
	backendKey   uint32
}

// NewPostgresClient validates config/credentials and builds a client. Missing
// credentials or invalid CA material fail closed before any network access.
func NewPostgresClient(cfg PostgresConfig, creds Credentials, opts PostgresClientOptions) (*PostgresClient, error) {
	normalized, err := normalizePostgresConfig(cfg)
	if err != nil {
		return nil, err
	}
	if creds.PostgresPassword == "" {
		return nil, &PostgresError{Code: "credentials_unavailable", Message: "PostgreSQL password is required", Retryable: false}
	}
	if normalized.CACertSecretRef != "" && strings.TrimSpace(creds.PostgresCACert) == "" {
		return nil, &PostgresError{Code: "credentials_unavailable", Message: "PostgreSQL CA certificate secret is missing", Retryable: false}
	}
	var roots *x509.CertPool
	if strings.TrimSpace(creds.PostgresCACert) != "" {
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(creds.PostgresCACert)) {
			return nil, &PostgresError{Code: "credentials_unavailable", Message: "PostgreSQL CA certificate is not valid PEM data", Retryable: false}
		}
	}
	if normalized.Retry.MaxAttempts <= 0 {
		normalized.Retry.MaxAttempts = 1
	}
	if normalized.Retry.InitialBackoff <= 0 {
		normalized.Retry.InitialBackoff = 50 * time.Millisecond
	}
	if normalized.Retry.MaxBackoff <= 0 {
		normalized.Retry.MaxBackoff = time.Minute
	}
	if normalized.Retry.InitialBackoff > normalized.Retry.MaxBackoff {
		normalized.Retry.InitialBackoff = normalized.Retry.MaxBackoff
	}
	c := &PostgresClient{
		cfg:          normalized,
		creds:        creds,
		opts:         opts,
		caRoots:      roots,
		serverParams: map[string]string{},
	}
	if c.opts.Now == nil {
		c.opts.Now = time.Now
	}
	if c.opts.Sleep == nil {
		c.opts.Sleep = sleepWithContext
	}
	if c.opts.Random == nil {
		c.opts.Random = rand.Reader
	}
	return c, nil
}

// NewPostgresClientFromConnector builds a client from a validated connector
// declaration using credentials resolved for one attempt.
func NewPostgresClientFromConnector(decl client.Connector, creds Credentials, opts PostgresClientOptions) (*PostgresClient, error) {
	cfg, err := PostgresConfigFromConnector(decl)
	if err != nil {
		return nil, err
	}
	return NewPostgresClient(cfg, creds, opts)
}

// Config returns the client's normalized, non-secret source configuration.
func (c *PostgresClient) Config() PostgresConfig { return c.cfg }

// RedactedDSN returns the client's connection string with the password
// redacted.
func (c *PostgresClient) RedactedDSN() string { return buildPostgresDSN(c.cfg, "[REDACTED]") }

func (c *PostgresClient) redact(message string) string {
	out := c.creds.Redact(message)
	if c.creds.PostgresPassword != "" {
		out = strings.ReplaceAll(out, c.creds.PostgresPassword, "[REDACTED]")
	}
	return RedactText(out)
}

func (c *PostgresClient) backoff(attempt int) time.Duration {
	d := c.cfg.Retry.InitialBackoff
	if d <= 0 {
		d = 50 * time.Millisecond
	}
	for i := 1; i < attempt; i++ {
		if c.cfg.Retry.MaxBackoff > 0 && d >= c.cfg.Retry.MaxBackoff/2 {
			return c.cfg.Retry.MaxBackoff
		}
		d *= 2
	}
	if c.cfg.Retry.MaxBackoff > 0 && d > c.cfg.Retry.MaxBackoff {
		d = c.cfg.Retry.MaxBackoff
	}
	return d
}

// Connect dials, negotiates TLS/authentication, verifies the role is not a
// superuser, and establishes a read-only transaction with bounded timeouts.
func (c *PostgresClient) Connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return &PostgresError{Code: "source_unreachable", Message: "PostgreSQL client is closed", Retryable: false}
	}
	if c.connected && c.conn != nil {
		return nil
	}
	attempts := c.cfg.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return lastErr
			}
			return classifyPostgresContext(ctx, "connect")
		}
		err := c.connectOnceLocked(ctx)
		if err == nil {
			return nil
		}
		lastErr = err
		var pe *PostgresError
		if !errors.As(err, &pe) || !pe.Retryable || attempt >= attempts {
			return err
		}
		if serr := c.opts.Sleep(ctx, c.backoff(attempt)); serr != nil {
			return classifyPostgresContext(ctx, "connect")
		}
	}
	return lastErr
}

func (c *PostgresClient) connectOnceLocked(ctx context.Context) error {
	connectCtx, cancel := context.WithTimeout(ctx, c.cfg.ConnectTimeout)
	defer cancel()

	addr := net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port))
	var conn net.Conn
	var err error
	if c.opts.DialContext != nil {
		conn, err = c.opts.DialContext(connectCtx, "tcp", addr)
	} else {
		d := &net.Dialer{Timeout: c.cfg.ConnectTimeout}
		conn, err = d.DialContext(connectCtx, "tcp", addr)
	}
	if err != nil {
		return c.classifyConnectIOError(connectCtx, err)
	}
	ok := false
	defer func() {
		if !ok && conn != nil {
			_ = conn.Close()
		}
	}()

	if deadline, has := connectCtx.Deadline(); has {
		_ = conn.SetDeadline(deadline)
	}
	var deadlineMu sync.Mutex
	deadlineFinished := false
	stop := context.AfterFunc(connectCtx, func() {
		deadlineMu.Lock()
		if !deadlineFinished {
			_ = conn.SetDeadline(time.Now())
		}
		deadlineMu.Unlock()
	})
	clearDeadline := func() {
		deadlineMu.Lock()
		deadlineFinished = true
		_ = conn.SetDeadline(time.Time{})
		deadlineMu.Unlock()
		stop()
	}
	defer clearDeadline()

	reader := bufio.NewReader(conn)

	if c.cfg.SSLMode != "disable" {
		if err := writeFullConn(conn, postgresSSLRequestBytes()); err != nil {
			return c.classifyConnectIOError(connectCtx, err)
		}
		var resp [1]byte
		if _, err := io.ReadFull(conn, resp[:]); err != nil {
			return c.classifyConnectIOError(connectCtx, err)
		}
		switch resp[0] {
		case 'S':
			tlsCfg := c.postgresTLSConfig()
			tlsConn := tls.Client(conn, tlsCfg)
			if err := tlsConn.HandshakeContext(connectCtx); err != nil {
				return c.classifyTLSError(connectCtx, err)
			}
			conn = tlsConn
			reader = bufio.NewReader(conn)
		case 'N':
			return &PostgresError{Code: "source_unreachable", Message: "PostgreSQL server does not support TLS but sslMode requires it", Retryable: false}
		default:
			return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL TLS negotiation response", Retryable: false}
		}
	}

	if err := writeFullConn(conn, postgresStartupBytes(c.cfg.Username, c.cfg.Database)); err != nil {
		return c.classifyConnectIOError(connectCtx, err)
	}

	c.conn = conn
	c.reader = reader
	c.connected = false
	c.txActive = false
	c.txAborted = false
	c.serverParams = map[string]string{}
	c.backendPID = 0
	c.backendKey = 0

	if err := c.startupHandshakeLocked(connectCtx); err != nil {
		c.dropConnLocked()
		return err
	}
	clearDeadline()
	if err := c.setupSessionLocked(ctx); err != nil {
		c.dropConnLocked()
		return err
	}
	c.connected = true
	ok = true
	return nil
}

func (c *PostgresClient) classifyConnectIOError(ctx context.Context, err error) *PostgresError {
	if ctx.Err() != nil {
		return classifyPostgresContext(ctx, "connect")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &PostgresError{Code: "source_timeout", Message: "PostgreSQL connection timed out", Retryable: true}
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "connection failed"
	}
	return &PostgresError{Code: "source_unreachable", Message: c.redact("PostgreSQL connection failed: " + msg), Retryable: true}
}

func (c *PostgresClient) classifyTLSError(ctx context.Context, err error) *PostgresError {
	if ctx.Err() != nil {
		return classifyPostgresContext(ctx, "TLS handshake")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &PostgresError{Code: "source_timeout", Message: "PostgreSQL TLS handshake timed out", Retryable: true}
	}
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	var rootsErr x509.SystemRootsError
	if errors.As(err, &unknownAuth) || errors.As(err, &hostErr) || errors.As(err, &certInvalid) || errors.As(err, &rootsErr) {
		return &PostgresError{Code: "source_unreachable", Message: c.redact("PostgreSQL TLS certificate verification failed: " + err.Error()), Retryable: false}
	}
	var recordErr tls.RecordHeaderError
	if errors.As(err, &recordErr) {
		return &PostgresError{Code: "source_unreachable", Message: "PostgreSQL TLS handshake failed: server did not speak TLS", Retryable: false}
	}
	return &PostgresError{Code: "source_unreachable", Message: c.redact("PostgreSQL TLS handshake failed: " + err.Error()), Retryable: false}
}

func (c *PostgresClient) postgresTLSConfig() *tls.Config {
	host := strings.Trim(c.cfg.Host, "[]")
	switch c.cfg.SSLMode {
	case "require":
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	case "verify-ca":
		roots := c.caRoots
		if roots == nil {
			if p, err := x509.SystemCertPool(); err == nil {
				roots = p
			} else {
				roots = x509.NewCertPool()
			}
		}
		return &tls.Config{
			ServerName:         host,
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("no server certificate presented")
				}
				intermediates := x509.NewCertPool()
				for _, cert := range cs.PeerCertificates[1:] {
					intermediates.AddCert(cert)
				}
				opts := x509.VerifyOptions{
					Roots:         roots,
					Intermediates: intermediates,
					KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
				}
				_, err := cs.PeerCertificates[0].Verify(opts)
				return err
			},
		}
	case "verify-full":
		return &tls.Config{ServerName: host, RootCAs: c.caRoots, MinVersion: tls.VersionTLS12}
	}
	return nil
}

func classifyPostgresContext(ctx context.Context, phase string) *PostgresError {
	if errors.Is(ctx.Err(), context.Canceled) {
		return &PostgresError{Code: "cancelled", Message: "PostgreSQL " + phase + " cancelled", Retryable: false}
	}
	return &PostgresError{Code: "source_timeout", Message: "PostgreSQL " + phase + " timed out", Retryable: true}
}

func (c *PostgresClient) setupSessionLocked(ctx context.Context) error {
	// Fail closed at the session level: even an accidental explicit
	// transaction is read-only unless the server ignores this setting (the
	// explicit BEGIN READ ONLY below remains authoritative).
	if _, err := c.simpleQueryLocked(ctx, "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY"); err != nil {
		return err
	}
	ms := c.cfg.StatementTimeout.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	if _, err := c.simpleQueryLocked(ctx, fmt.Sprintf("SET statement_timeout = %d", ms)); err != nil {
		return err
	}
	// Superuser roles are refused in v1; operators must use a least-privilege
	// read-only role.
	roleRes, err := c.simpleQueryLocked(ctx, "SELECT rolSuper FROM pg_catalog.pg_roles WHERE rolname = current_user")
	if err != nil {
		return err
	}
	if len(roleRes.Rows) != 1 || len(roleRes.Rows[0]) != 1 || roleRes.Rows[0][0].Type != PostgresTypeBoolean {
		return &PostgresError{Code: "auth_failed", Message: "could not verify PostgreSQL role is non-superuser", Retryable: false}
	}
	if roleRes.Rows[0][0].Value != "false" {
		return &PostgresError{Code: "auth_failed", Message: "PostgreSQL superuser role is refused; configure a least-privilege read-only role", Retryable: false}
	}
	if _, err := c.simpleQueryLocked(ctx, "BEGIN TRANSACTION READ ONLY"); err != nil {
		return err
	}
	if !c.txActive {
		return &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL did not start a read-only transaction", Retryable: false}
	}
	if _, err := c.simpleQueryLocked(ctx, "SET LOCAL TIME ZONE 'UTC'"); err != nil {
		return err
	}
	if !c.txActive {
		return &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL read-only transaction was not preserved", Retryable: false}
	}
	return nil
}

// Close rolls back any open read-only transaction, sends Terminate, and closes
// the connection. It is idempotent.
func (c *PostgresClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.conn == nil {
		return nil
	}
	if c.opts.Now != nil {
		_ = c.conn.SetDeadline(c.opts.Now().Add(time.Second))
	}
	_ = c.writeMessageLocked('X', nil)
	err := c.conn.Close()
	c.conn = nil
	c.reader = nil
	c.connected = false
	c.txActive = false
	c.txAborted = false
	return err
}

func (c *PostgresClient) dropConnLocked() {
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn = nil
	c.reader = nil
	c.connected = false
	c.txActive = false
	c.txAborted = false
}

func (c *PostgresClient) requireConnectedLocked() error {
	if c.closed {
		return &PostgresError{Code: "source_unreachable", Message: "PostgreSQL client is closed", Retryable: false}
	}
	if c.conn == nil || !c.connected || c.reader == nil {
		return &PostgresError{Code: "source_unreachable", Message: "PostgreSQL client is not connected", Retryable: false}
	}
	return nil
}

func (c *PostgresClient) beginOpLocked(ctx context.Context, timeout time.Duration) (context.Context, func()) {
	opCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		opCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	conn := c.conn
	if conn != nil {
		if deadline, has := opCtx.Deadline(); has {
			_ = conn.SetDeadline(deadline)
		} else {
			_ = conn.SetDeadline(time.Time{})
		}
	}
	var mu sync.Mutex
	finished := false
	var stop func() bool
	if conn != nil {
		stop = context.AfterFunc(opCtx, func() {
			mu.Lock()
			if !finished {
				_ = conn.SetDeadline(time.Now())
			}
			mu.Unlock()
		})
	}
	return opCtx, func() {
		mu.Lock()
		finished = true
		if conn != nil {
			_ = conn.SetDeadline(time.Time{})
		}
		mu.Unlock()
		if stop != nil {
			stop()
		}
		if cancel != nil {
			cancel()
		}
	}
}

// ---- wire framing ----

var errPostgresProtocol = errors.New("postgres protocol error")

func postgresProtocolErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errPostgresProtocol, fmt.Sprintf(format, args...))
}

func postgresSSLRequestBytes() []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint32(b[0:4], 8)
	binary.BigEndian.PutUint32(b[4:8], postgresSSLRequestCode)
	return b
}

func postgresStartupBytes(user, database string) []byte {
	var body []byte
	body = binary.BigEndian.AppendUint32(body, postgresProtocolVersion)
	body = appendCString(body, "user")
	body = appendCString(body, user)
	body = appendCString(body, "database")
	body = appendCString(body, database)
	body = appendCString(body, "application_name")
	body = appendCString(body, postgresApplicationName)
	body = appendCString(body, "client_encoding")
	body = appendCString(body, "UTF8")
	body = append(body, 0)
	out := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:], body)
	return out
}

func appendCString(b []byte, s string) []byte {
	b = append(b, s...)
	return append(b, 0)
}

func writeFullConn(conn net.Conn, data []byte) error {
	for len(data) > 0 {
		n, err := conn.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func (c *PostgresClient) writeMessageLocked(typ byte, payload []byte) error {
	if c.conn == nil {
		return &PostgresError{Code: "source_unreachable", Message: "PostgreSQL client is not connected", Retryable: false}
	}
	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(4+len(payload)))
	copy(buf[5:], payload)
	return writeFullConn(c.conn, buf)
}

func (c *PostgresClient) writeFrontendLocked(ctx context.Context, data []byte) error {
	if c.conn == nil {
		return &PostgresError{Code: "source_unreachable", Message: "PostgreSQL client is not connected", Retryable: false}
	}
	if err := writeFullConn(c.conn, data); err != nil {
		return c.ioErrorLocked(ctx, err, "query")
	}
	return nil
}

func (c *PostgresClient) readHeaderLocked() (byte, int64, error) {
	var header [5]byte
	if _, err := io.ReadFull(c.reader, header[:]); err != nil {
		return 0, 0, err
	}
	typ := header[0]
	length := int64(binary.BigEndian.Uint32(header[1:5]))
	if length < 4 {
		return 0, 0, postgresProtocolErr("invalid message length %d", length)
	}
	return typ, length - 4, nil
}

func (c *PostgresClient) readPayloadLocked(payloadLen, capBytes int64) ([]byte, error) {
	if payloadLen < 0 {
		return nil, postgresProtocolErr("negative message length")
	}
	if capBytes > 0 && payloadLen > capBytes {
		return nil, postgresProtocolErr("message length %d exceeds limit %d", payloadLen, capBytes)
	}
	payload := make([]byte, payloadLen)
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func (c *PostgresClient) ioErrorLocked(ctx context.Context, err error, phase string) *PostgresError {
	if errors.Is(err, errPostgresProtocol) {
		msg := strings.TrimPrefix(err.Error(), errPostgresProtocol.Error()+": ")
		return &PostgresError{Code: "source_inconsistent", Message: c.redact("invalid PostgreSQL protocol response: " + msg), Retryable: true}
	}
	if ctx.Err() != nil {
		return classifyPostgresContext(ctx, phase)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &PostgresError{Code: "source_timeout", Message: "PostgreSQL " + phase + " timed out", Retryable: true}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &PostgresError{Code: "source_unreachable", Message: "PostgreSQL connection closed unexpectedly", Retryable: true}
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "I/O failed"
	}
	return &PostgresError{Code: "source_unreachable", Message: c.redact("PostgreSQL connection failed: " + msg), Retryable: true}
}

// ---- startup and authentication ----

type scramClientState struct {
	nonce           string
	clientFirstBare string
	clientFirst     string
	serverFirst     string
	authMessage     string
	serverSignature []byte
	done            bool
}

func (c *PostgresClient) startupHandshakeLocked(ctx context.Context) error {
	var scram *scramClientState
	authOK := false
	for {
		typ, payloadLen, err := c.readHeaderLocked()
		if err != nil {
			c.dropConnLocked()
			return c.ioErrorLocked(ctx, err, "connect")
		}
		payload, err := c.readPayloadLocked(payloadLen, maxPostgresControlMessageBytes)
		if err != nil {
			c.dropConnLocked()
			return c.ioErrorLocked(ctx, err, "connect")
		}
		switch typ {
		case 'R':
			if len(payload) < 4 {
				c.dropConnLocked()
				return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL authentication message", Retryable: false}
			}
			authType := binary.BigEndian.Uint32(payload[0:4])
			switch authType {
			case 0:
				authOK = true
			case 3:
				data := appendCString(nil, c.creds.PostgresPassword)
				if err := c.writeFrontendLocked(ctx, postgresFrontendMessage('p', data)); err != nil {
					c.dropConnLocked()
					return err
				}
			case 5:
				if len(payload) < 8 {
					c.dropConnLocked()
					return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL MD5 authentication message", Retryable: false}
				}
				salt := payload[4:8]
				inner := md5.Sum([]byte(c.creds.PostgresPassword + c.cfg.Username))
				outer := md5.Sum(append([]byte(hex.EncodeToString(inner[:])), salt...))
				data := appendCString(nil, "md5"+hex.EncodeToString(outer[:]))
				if err := c.writeFrontendLocked(ctx, postgresFrontendMessage('p', data)); err != nil {
					c.dropConnLocked()
					return err
				}
			case 10:
				mechs, err := parsePostgresSASLMechanisms(payload[4:])
				if err != nil {
					c.dropConnLocked()
					return postgresAuthProtocolError()
				}
				hasSCRAM := false
				for _, m := range mechs {
					if m == "SCRAM-SHA-256" {
						hasSCRAM = true
					}
				}
				if !hasSCRAM {
					c.dropConnLocked()
					return &PostgresError{Code: "auth_failed", Message: "PostgreSQL server did not offer a supported authentication method", Retryable: false}
				}
				state, err := c.newSCRAMClientState()
				if err != nil {
					c.dropConnLocked()
					return &PostgresError{Code: "source_inconsistent", Message: "cannot generate PostgreSQL SCRAM nonce", Retryable: false}
				}
				scram = state
				var sasl []byte
				sasl = appendCString(sasl, "SCRAM-SHA-256")
				sasl = binary.BigEndian.AppendUint32(sasl, uint32(len(state.clientFirst)))
				sasl = append(sasl, state.clientFirst...)
				if err := c.writeFrontendLocked(ctx, postgresFrontendMessage('p', sasl)); err != nil {
					c.dropConnLocked()
					return err
				}
			case 11:
				if scram == nil {
					c.dropConnLocked()
					return postgresAuthProtocolError()
				}
				final, err := c.scramClientFinal(scram, string(payload[4:]))
				if err != nil {
					c.dropConnLocked()
					return err
				}
				if err := c.writeFrontendLocked(ctx, postgresFrontendMessage('p', []byte(final))); err != nil {
					c.dropConnLocked()
					return err
				}
			case 12:
				if scram == nil {
					c.dropConnLocked()
					return postgresAuthProtocolError()
				}
				if err := c.scramVerifyServerFinal(scram, string(payload[4:])); err != nil {
					c.dropConnLocked()
					return err
				}
				scram.done = true
			case 2, 7, 9:
				c.dropConnLocked()
				return &PostgresError{Code: "auth_failed", Message: "PostgreSQL server requested an unsupported authentication method", Retryable: false}
			default:
				c.dropConnLocked()
				return &PostgresError{Code: "auth_failed", Message: "PostgreSQL server requested an unsupported authentication method", Retryable: false}
			}
		case 'K':
			if len(payload) == 8 {
				c.backendPID = binary.BigEndian.Uint32(payload[0:4])
				c.backendKey = binary.BigEndian.Uint32(payload[4:8])
			}
		case 'S':
			name, val, err := parsePostgresParameterStatus(payload)
			if err == nil {
				c.serverParams[name] = val
			}
		case 'N':
			// Ignore notices during startup.
		case 'Z':
			if len(payload) != 1 {
				c.dropConnLocked()
				return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL ReadyForQuery message", Retryable: false}
			}
			if !authOK {
				c.dropConnLocked()
				return &PostgresError{Code: "auth_failed", Message: "PostgreSQL authentication did not complete", Retryable: false}
			}
			if scram != nil && !scram.done {
				c.dropConnLocked()
				return &PostgresError{Code: "auth_failed", Message: "PostgreSQL SCRAM authentication did not complete", Retryable: false}
			}
			if err := c.observeReadyStatusLocked(payload[0]); err != nil {
				c.dropConnLocked()
				return err
			}
			return nil
		case 'E':
			pe := c.parseErrorResponseLocked(payload)
			c.dropConnLocked()
			return pe
		default:
			c.dropConnLocked()
			return &PostgresError{Code: "source_inconsistent", Message: fmt.Sprintf("unexpected PostgreSQL startup message type %q", string(typ)), Retryable: false}
		}
	}
}

func postgresFrontendMessage(typ byte, payload []byte) []byte {
	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(4+len(payload)))
	copy(buf[5:], payload)
	return buf
}

func postgresAuthProtocolError() *PostgresError {
	return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL authentication exchange", Retryable: false}
}

func parsePostgresSASLMechanisms(data []byte) ([]string, error) {
	var out []string
	rest := data
	for {
		idx := strings.IndexByte(string(rest), 0)
		if idx < 0 {
			return nil, fmt.Errorf("unterminated SASL mechanism list")
		}
		if idx == 0 {
			return out, nil
		}
		out = append(out, string(rest[:idx]))
		rest = rest[idx+1:]
	}
}

func (c *PostgresClient) newSCRAMClientState() (*scramClientState, error) {
	var nonceBytes [18]byte
	if _, err := io.ReadFull(c.opts.Random, nonceBytes[:]); err != nil {
		return nil, err
	}
	nonce := base64.StdEncoding.EncodeToString(nonceBytes[:])
	bare := "n=,r=" + nonce
	return &scramClientState{
		nonce:           nonce,
		clientFirstBare: bare,
		clientFirst:     "n,," + bare,
	}, nil
}

func parseSCRAMAttributes(msg string) (map[string]string, error) {
	attrs := map[string]string{}
	if msg == "" {
		return attrs, nil
	}
	for _, part := range strings.Split(msg, ",") {
		eq := strings.IndexByte(part, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("malformed SCRAM attribute")
		}
		key := part[:eq]
		if _, dup := attrs[key]; dup {
			return nil, fmt.Errorf("duplicate SCRAM attribute")
		}
		attrs[key] = part[eq+1:]
	}
	return attrs, nil
}

func (c *PostgresClient) scramClientFinal(state *scramClientState, serverFirst string) (string, error) {
	attrs, err := parseSCRAMAttributes(serverFirst)
	if err != nil {
		return "", &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL SCRAM server-first message", Retryable: false}
	}
	if e := attrs["e"]; e != "" {
		return "", &PostgresError{Code: "auth_failed", Message: c.redact("PostgreSQL authentication failed: " + e), Retryable: false}
	}
	serverNonce := attrs["r"]
	if serverNonce == "" || !strings.HasPrefix(serverNonce, state.nonce) || len(serverNonce) <= len(state.nonce) {
		return "", &PostgresError{Code: "auth_failed", Message: "PostgreSQL SCRAM server nonce is invalid", Retryable: false}
	}
	salt, err := base64.StdEncoding.DecodeString(attrs["s"])
	if err != nil || len(salt) == 0 {
		return "", &PostgresError{Code: "auth_failed", Message: "PostgreSQL SCRAM salt is invalid", Retryable: false}
	}
	iterations, err := strconv.Atoi(attrs["i"])
	if err != nil || iterations < 1 || iterations > 1_000_000 {
		return "", &PostgresError{Code: "auth_failed", Message: "PostgreSQL SCRAM iteration count is invalid", Retryable: false}
	}
	salted := pbkdf2SHA256([]byte(c.creds.PostgresPassword), salt, iterations)
	clientKey := hmacSHA256Bytes(salted, []byte("Client Key"))
	storedKey := sha256.Sum256(clientKey)
	clientFinalWithoutProof := "c=biws,r=" + serverNonce
	authMessage := state.clientFirstBare + "," + serverFirst + "," + clientFinalWithoutProof
	signature := hmacSHA256Bytes(storedKey[:], []byte(authMessage))
	proof := make([]byte, len(clientKey))
	for i := range clientKey {
		proof[i] = clientKey[i] ^ signature[i]
	}
	serverKey := hmacSHA256Bytes(salted, []byte("Server Key"))
	state.serverFirst = serverFirst
	state.authMessage = authMessage
	state.serverSignature = hmacSHA256Bytes(serverKey, []byte(authMessage))
	return clientFinalWithoutProof + ",p=" + base64.StdEncoding.EncodeToString(proof), nil
}

func (c *PostgresClient) scramVerifyServerFinal(state *scramClientState, serverFinal string) error {
	attrs, err := parseSCRAMAttributes(serverFinal)
	if err != nil {
		return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL SCRAM server-final message", Retryable: false}
	}
	if e := attrs["e"]; e != "" {
		return &PostgresError{Code: "auth_failed", Message: c.redact("PostgreSQL authentication failed: " + e), Retryable: false}
	}
	got, err := base64.StdEncoding.DecodeString(attrs["v"])
	if err != nil || len(got) == 0 {
		return &PostgresError{Code: "auth_failed", Message: "PostgreSQL SCRAM server signature is invalid", Retryable: false}
	}
	if !hmac.Equal(got, state.serverSignature) {
		return &PostgresError{Code: "auth_failed", Message: "PostgreSQL SCRAM server signature verification failed", Retryable: false}
	}
	return nil
}

func hmacSHA256Bytes(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func pbkdf2SHA256(password, salt []byte, iterations int) []byte {
	mac := hmac.New(sha256.New, password)
	mac.Write(salt)
	var counter [4]byte
	binary.BigEndian.PutUint32(counter[:], 1)
	mac.Write(counter[:])
	u := mac.Sum(nil)
	out := append([]byte(nil), u...)
	for i := 1; i < iterations; i++ {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(nil)
		for j := range out {
			out[j] ^= u[j]
		}
	}
	return out
}

type postgresErrorFields struct {
	Severity string
	SQLState string
	Message  string
}

func parsePostgresErrorPayload(payload []byte) (postgresErrorFields, error) {
	var out postgresErrorFields
	i := 0
	for i < len(payload) {
		code := payload[i]
		i++
		if code == 0 {
			if i != len(payload) {
				return out, fmt.Errorf("trailing error fields")
			}
			return out, nil
		}
		end := i
		for end < len(payload) && payload[end] != 0 {
			end++
		}
		if end >= len(payload) {
			return out, fmt.Errorf("unterminated error field")
		}
		val := string(payload[i:end])
		i = end + 1
		switch code {
		case 'S', 'V':
			out.Severity = val
		case 'C':
			out.SQLState = val
		case 'M':
			out.Message = val
		}
	}
	return out, nil
}

func sanitizePostgresServerMessage(msg string) string {
	msg = strings.ToValidUTF8(msg, "")
	msg = strings.ReplaceAll(msg, "\r", " ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > maxPostgresServerMessageLen {
		msg = msg[:maxPostgresServerMessageLen] + "..."
	}
	return msg
}

func (c *PostgresClient) parseErrorResponseLocked(payload []byte) *PostgresError {
	fields, err := parsePostgresErrorPayload(payload)
	if err != nil {
		return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL error response", Retryable: true}
	}
	return c.classifyPostgresServerError(fields.Severity, fields.SQLState, fields.Message)
}

func (c *PostgresClient) classifyPostgresServerError(severity, sqlstate, serverMessage string) *PostgresError {
	safe := sanitizePostgresServerMessage(serverMessage)
	safe = c.redact(safe)
	if safe == "" {
		safe = "PostgreSQL server returned an error"
	}
	prefix := "PostgreSQL: " + safe
	mk := func(code, msg string, retryable bool) *PostgresError {
		return &PostgresError{Code: code, Message: c.redact(msg), Retryable: retryable, SQLState: sqlstate, Severity: severity}
	}
	switch sqlstate {
	case "28000", "28P01", "2BP01":
		return mk("auth_failed", prefix, false)
	case "42501":
		return mk("auth_failed", "PostgreSQL permission denied: "+safe, false)
	case "3D000":
		return mk(DiagInvalidConnector, "PostgreSQL database does not exist: "+safe, false)
	case "25006":
		return mk(DiagInvalidConnector, "PostgreSQL refused a non-read-only statement: "+safe, false)
	case "42601", "42P18", "42P02", "42704":
		return mk(DiagInvalidConnector, "PostgreSQL query error: "+safe, false)
	case "42P01", "42703", "42804", "42883", "42846", "42P10":
		return mk("schema_changed", "PostgreSQL query no longer matches the source schema: "+safe, false)
	case "57014":
		return mk("source_timeout", "PostgreSQL statement was cancelled or timed out: "+safe, true)
	case "40001", "40P01", "55P03":
		return mk("source_inconsistent", "PostgreSQL snapshot/lock conflict: "+safe, true)
	}
	if len(sqlstate) >= 2 {
		switch sqlstate[:2] {
		case "08":
			return mk("source_unreachable", prefix, true)
		case "57", "58", "53":
			return mk("source_unreachable", prefix, true)
		case "22", "23", "25", "20":
			return mk("source_inconsistent", prefix, false)
		case "42":
			return mk(DiagInvalidConnector, "PostgreSQL query error: "+safe, false)
		case "28", "2B":
			return mk("auth_failed", prefix, false)
		}
	}
	return mk("source_inconsistent", prefix, false)
}

func parsePostgresParameterStatus(payload []byte) (string, string, error) {
	first := strings.IndexByte(string(payload), 0)
	if first < 0 || first+1 >= len(payload) {
		return "", "", fmt.Errorf("malformed parameter status")
	}
	name := string(payload[:first])
	rest := payload[first+1:]
	second := strings.IndexByte(string(rest), 0)
	if second < 0 {
		return "", "", fmt.Errorf("malformed parameter status")
	}
	return name, string(rest[:second]), nil
}

// ---- message readers shared by simple/extended queries ----

func (c *PostgresClient) observeReadyStatusLocked(status byte) error {
	switch status {
	case 'I':
		c.txActive = false
		c.txAborted = false
	case 'T':
		c.txActive = true
		c.txAborted = false
	case 'E':
		c.txActive = true
		c.txAborted = true
	default:
		return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL transaction status", Retryable: false}
	}
	return nil
}

func (c *PostgresClient) readBackendControlMessageLocked(ctx context.Context, phase string) (byte, []byte, error) {
	typ, payloadLen, err := c.readHeaderLocked()
	if err != nil {
		c.dropConnLocked()
		return 0, nil, c.ioErrorLocked(ctx, err, phase)
	}
	payload, err := c.readPayloadLocked(payloadLen, maxPostgresControlMessageBytes)
	if err != nil {
		c.dropConnLocked()
		return 0, nil, c.ioErrorLocked(ctx, err, phase)
	}
	return typ, payload, nil
}

type simplePostgresResult struct {
	Columns []PostgresColumn
	Rows    [][]PostgresValue
	Tag     string
	Status  byte
}

func (c *PostgresClient) simpleQueryLocked(ctx context.Context, query string) (simplePostgresResult, error) {
	if c.conn == nil || c.reader == nil {
		return simplePostgresResult{}, &PostgresError{Code: "source_unreachable", Message: "PostgreSQL client is not connected", Retryable: false}
	}
	opCtx, cleanup := c.beginOpLocked(ctx, c.cfg.StatementTimeout)
	defer cleanup()
	msg := postgresFrontendMessage('Q', appendCString(nil, query))
	if err := c.writeFrontendLocked(opCtx, msg); err != nil {
		c.dropConnLocked()
		return simplePostgresResult{}, err
	}
	var result simplePostgresResult
	var columns []PostgresColumn
	haveColumns := false
	var serverErr *PostgresError
	var status byte
	gotReady := false
	for !gotReady {
		typ, payload, err := c.readBackendControlMessageLocked(opCtx, "query")
		if err != nil {
			return simplePostgresResult{}, err
		}
		if serverErr != nil {
			if typ == 'Z' {
				if len(payload) != 1 {
					c.dropConnLocked()
					return simplePostgresResult{}, &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL ReadyForQuery message", Retryable: false}
				}
				status = payload[0]
				gotReady = true
			}
			continue
		}
		switch typ {
		case 'E':
			serverErr = c.parseErrorResponseLocked(payload)
		case 'T':
			if haveColumns {
				c.dropConnLocked()
				return simplePostgresResult{}, &PostgresError{Code: "source_inconsistent", Message: "duplicate PostgreSQL RowDescription", Retryable: true}
			}
			cols, err := parsePostgresRowDescription(payload)
			if err != nil {
				c.dropConnLocked()
				return simplePostgresResult{}, &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL RowDescription", Retryable: true}
			}
			columns = cols
			result.Columns = cols
			haveColumns = true
		case 'D':
			if !haveColumns {
				c.dropConnLocked()
				return simplePostgresResult{}, &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL DataRow arrived before RowDescription", Retryable: true}
			}
			row, _, err := parsePostgresDataRow(payload, columns)
			if err != nil {
				c.dropConnLocked()
				return simplePostgresResult{}, &PostgresError{Code: "source_inconsistent", Message: c.redact("invalid PostgreSQL row value: " + err.Error()), Retryable: true}
			}
			result.Rows = append(result.Rows, row)
		case 'C':
			result.Tag = parseCStringPrefix(payload)
		case 'S':
			if name, val, err := parsePostgresParameterStatus(payload); err == nil {
				c.serverParams[name] = val
			}
		case 'N', 'A':
			// Notices and notifications are ignored.
		case 'I':
			// EmptyQueryResponse; internal commands are never empty.
		case 'Z':
			if len(payload) != 1 {
				c.dropConnLocked()
				return simplePostgresResult{}, &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL ReadyForQuery message", Retryable: false}
			}
			status = payload[0]
			gotReady = true
		default:
			c.dropConnLocked()
			return simplePostgresResult{}, &PostgresError{Code: "source_inconsistent", Message: fmt.Sprintf("unexpected PostgreSQL message type %q", string(typ)), Retryable: true}
		}
	}
	result.Status = status
	if err := c.observeReadyStatusLocked(status); err != nil {
		c.dropConnLocked()
		return simplePostgresResult{}, err
	}
	if serverErr != nil {
		return simplePostgresResult{}, serverErr
	}
	return result, nil
}

func parseCStringPrefix(payload []byte) string {
	idx := strings.IndexByte(string(payload), 0)
	if idx < 0 {
		return ""
	}
	return string(payload[:idx])
}

func parsePostgresRowDescription(payload []byte) ([]PostgresColumn, error) {
	if len(payload) < 2 {
		return nil, fmt.Errorf("short RowDescription")
	}
	count := int(int16(binary.BigEndian.Uint16(payload[0:2])))
	if count < 0 {
		return nil, fmt.Errorf("negative column count")
	}
	offset := 2
	cols := make([]PostgresColumn, 0, count)
	for i := 0; i < count; i++ {
		zero := -1
		for j := offset; j < len(payload); j++ {
			if payload[j] == 0 {
				zero = j
				break
			}
		}
		if zero < 0 {
			return nil, fmt.Errorf("unterminated column name")
		}
		name := string(payload[offset:zero])
		if !utf8.ValidString(name) {
			return nil, fmt.Errorf("invalid UTF-8 column name")
		}
		offset = zero + 1
		if offset+18 > len(payload) {
			return nil, fmt.Errorf("truncated column descriptor")
		}
		typeOID := binary.BigEndian.Uint32(payload[offset+6 : offset+10])
		typeSize := int16(binary.BigEndian.Uint16(payload[offset+10 : offset+12]))
		typeModifier := int32(binary.BigEndian.Uint32(payload[offset+12 : offset+16]))
		format := int16(binary.BigEndian.Uint16(payload[offset+16 : offset+18]))
		offset += 18
		if format != 0 {
			return nil, fmt.Errorf("binary result format is not supported")
		}
		cols = append(cols, PostgresColumn{
			Ordinal:      i + 1,
			Name:         name,
			Type:         postgresTypeName(typeOID),
			TypeOID:      typeOID,
			TypeSize:     typeSize,
			TypeModifier: typeModifier,
		})
	}
	if offset != len(payload) {
		return nil, fmt.Errorf("trailing bytes in RowDescription")
	}
	return cols, nil
}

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
func CanonicalizePostgresValue(typ PostgresValueType, raw string) (PostgresValue, error) {
	canonical, err := canonicalizePostgresValue(typ, raw)
	if err != nil {
		return PostgresValue{}, &PostgresError{Code: DiagInvalidConnector, Message: "invalid PostgreSQL value: " + err.Error(), Retryable: false}
	}
	return PostgresValue{Type: typ, Value: canonical}, nil
}

func canonicalizePostgresValue(typ PostgresValueType, raw string) (string, error) {
	switch typ {
	case PostgresTypeNull:
		if raw != "" {
			return "", fmt.Errorf("null value must be empty")
		}
		return "", nil
	case PostgresTypeBoolean:
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "t", "true", "1", "yes", "on":
			return "true", nil
		case "f", "false", "0", "no", "off":
			return "false", nil
		default:
			return "", fmt.Errorf("invalid boolean %q", raw)
		}
	case PostgresTypeNumber:
		return canonicalPostgresNumber(raw)
	case PostgresTypeTimestamp:
		return canonicalPostgresTimestamp(raw)
	case PostgresTypeDate:
		return canonicalPostgresDate(raw)
	case PostgresTypeText:
		if !utf8.ValidString(raw) {
			return "", fmt.Errorf("text value is not valid UTF-8")
		}
		return raw, nil
	case PostgresTypeBytes:
		s := strings.TrimSpace(raw)
		if strings.HasPrefix(s, `\x`) || strings.HasPrefix(s, `\X`) {
			s = s[2:]
		}
		if len(s)%2 != 0 {
			return "", fmt.Errorf("bytea hex value has odd length")
		}
		if _, err := hex.DecodeString(s); err != nil {
			return "", fmt.Errorf("bytea hex value is invalid")
		}
		return strings.ToLower(s), nil
	}
	return "", fmt.Errorf("unknown value type %q", string(typ))
}

// ValidatePostgresValue checks that a value is typed and canonical.
func ValidatePostgresValue(v PostgresValue) error {
	canonical, err := canonicalizePostgresValue(v.Type, v.Value)
	if err != nil {
		return err
	}
	if canonical != v.Value {
		return fmt.Errorf("value is not canonical for type %s", v.Type)
	}
	return nil
}

func canonicalPostgresNumber(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("number is empty")
	}
	switch strings.ToLower(s) {
	case "nan":
		return "NaN", nil
	case "infinity", "+infinity", "inf", "+inf":
		return "Infinity", nil
	case "-infinity", "-inf":
		return "-Infinity", nil
	}
	if len(s) > maxPostgresValueLength {
		return "", fmt.Errorf("number is too long")
	}
	sign := ""
	if s[0] == '+' || s[0] == '-' {
		if s[0] == '-' {
			sign = "-"
		}
		s = s[1:]
	}
	if s == "" {
		return "", fmt.Errorf("invalid number")
	}
	exp := 0
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		e, err := strconv.Atoi(s[idx+1:])
		if err != nil || e > 100000 || e < -100000 {
			return "", fmt.Errorf("invalid number exponent")
		}
		exp = e
		s = s[:idx]
	}
	dot := strings.IndexByte(s, '.')
	intPart := s
	fracPart := ""
	if dot >= 0 {
		intPart = s[:dot]
		fracPart = s[dot+1:]
		if strings.Contains(fracPart, ".") {
			return "", fmt.Errorf("invalid number")
		}
	}
	if intPart == "" && fracPart == "" {
		return "", fmt.Errorf("invalid number")
	}
	for _, part := range []string{intPart, fracPart} {
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return "", fmt.Errorf("invalid number")
			}
		}
	}
	digits := strings.TrimLeft(intPart+fracPart, "0")
	scale := len(fracPart) - exp
	// Strip trailing zeros in the significant digits, shifting the scale.
	if digits == "" {
		return "0", nil
	}
	trimmed := strings.TrimRight(digits, "0")
	scale -= len(digits) - len(trimmed)
	digits = trimmed
	if len(digits)+absInt(scale) > maxPostgresValueLength {
		return "", fmt.Errorf("number is too long")
	}
	var out string
	if scale > 0 {
		if len(digits) <= scale {
			out = "0." + strings.Repeat("0", scale-len(digits)) + digits
		} else {
			cut := len(digits) - scale
			out = digits[:cut] + "." + digits[cut:]
		}
	} else {
		out = digits + strings.Repeat("0", -scale)
	}
	return sign + out, nil
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func canonicalPostgresTimestamp(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("timestamp is empty")
	}
	layouts := []string{
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999Z0700",
		"2006-01-02 15:04:05.999999999Z07",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05Z0700",
		"2006-01-02 15:04:05Z07",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		time.RFC3339Nano,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format(time.RFC3339Nano), nil
		}
	}
	return "", fmt.Errorf("invalid timestamp %q", raw)
}

func canonicalPostgresDate(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return "", fmt.Errorf("invalid date %q", raw)
	}
	return t.Format("2006-01-02"), nil
}

func decodePostgresWireValue(col PostgresColumn, raw []byte) (PostgresValue, error) {
	typ := postgresValueTypeForOID(col.TypeOID)
	canonical, err := canonicalizePostgresValue(typ, string(raw))
	if err != nil {
		return PostgresValue{}, fmt.Errorf("column %q: %v", col.Name, err)
	}
	return PostgresValue{Type: typ, Value: canonical}, nil
}

func parsePostgresDataRow(payload []byte, columns []PostgresColumn) ([]PostgresValue, int64, error) {
	if len(payload) < 2 {
		return nil, 0, fmt.Errorf("short DataRow")
	}
	count := int(int16(binary.BigEndian.Uint16(payload[0:2])))
	if count < 0 {
		return nil, 0, fmt.Errorf("negative DataRow column count")
	}
	if count != len(columns) {
		return nil, 0, fmt.Errorf("DataRow column count %d does not match RowDescription count %d", count, len(columns))
	}
	offset := 2
	row := make([]PostgresValue, count)
	var total int64
	for i := 0; i < count; i++ {
		if offset+4 > len(payload) {
			return nil, 0, fmt.Errorf("truncated DataRow value length")
		}
		n := int32(binary.BigEndian.Uint32(payload[offset : offset+4]))
		offset += 4
		if n == -1 {
			row[i] = PostgresNullValue()
			continue
		}
		if n < 0 {
			return nil, 0, fmt.Errorf("invalid DataRow value length")
		}
		if offset+int(n) > len(payload) {
			return nil, 0, fmt.Errorf("truncated DataRow value")
		}
		raw := payload[offset : offset+int(n)]
		offset += int(n)
		total += int64(n)
		v, err := decodePostgresWireValue(columns[i], raw)
		if err != nil {
			return nil, 0, err
		}
		row[i] = v
	}
	if offset != len(payload) {
		return nil, 0, fmt.Errorf("trailing bytes in DataRow")
	}
	return row, total, nil
}

// ---- read-only query validation ----

// ValidatePostgresQuery enforces the v1 read-only query contract: one
// non-empty SELECT or WITH statement, bounded to 16 KiB, with no statements
// or data-modifying keywords outside string literals, quoted identifiers,
// comments, and dollar-quoted strings.
func ValidatePostgresQuery(query string) error {
	q := strings.TrimSpace(query)
	if q == "" {
		return postgresConfigError("extraction query is required")
	}
	if len(q) > maxQueryBytes {
		return postgresConfigError(fmt.Sprintf("query is %d bytes; the limit is %d", len(q), maxQueryBytes))
	}
	if strings.ContainsRune(q, 0) {
		return postgresConfigError("query must not contain NUL bytes")
	}
	if strings.HasSuffix(q, ";") {
		q = strings.TrimSpace(strings.TrimSuffix(q, ";"))
		if q == "" {
			return postgresConfigError("query must be a single read-only SELECT or WITH statement")
		}
	}
	tokens, err := scanPostgresQueryTokens(q)
	if err != nil {
		return postgresConfigError(err.Error())
	}
	if len(tokens) == 0 {
		return postgresConfigError("query must be a single read-only SELECT or WITH statement")
	}
	first := strings.ToLower(tokens[0])
	if first != "select" && first != "with" {
		return postgresConfigError("query must be a single read-only SELECT or WITH statement")
	}
	hasSelect := false
	forbidden := map[string]bool{
		"insert": true, "update": true, "delete": true, "merge": true,
		"create": true, "alter": true, "drop": true, "truncate": true,
		"grant": true, "revoke": true, "copy": true, "call": true,
		"do": true, "vacuum": true, "analyze": true, "refresh": true,
		"reindex": true, "cluster": true, "lock": true, "comment": true,
		"set": true, "reset": true, "show": true, "begin": true,
		"start": true, "commit": true, "rollback": true, "savepoint": true,
		"release": true, "prepare": true, "execute": true, "deallocate": true,
		"listen": true, "notify": true, "unlisten": true, "load": true,
		"into": true,
	}
	for i, tok := range tokens {
		lower := strings.ToLower(tok)
		if lower == "select" {
			hasSelect = true
		}
		if forbidden[lower] {
			return postgresConfigError(fmt.Sprintf("query must be read-only; keyword %q is not allowed", lower))
		}
		if lower == "for" && i+1 < len(tokens) {
			next := strings.ToLower(tokens[i+1])
			if next == "update" || next == "share" {
				return postgresConfigError("query must not use row-locking clauses in a read-only transaction")
			}
		}
	}
	if first == "with" && !hasSelect {
		return postgresConfigError("WITH query must contain a read-only SELECT")
	}
	return nil
}

func skipPostgresSingleQuoted(q string, start int, escapes bool) (int, error) {
	i := start + 1
	for i < len(q) {
		if escapes && q[i] == '\\' && i+1 < len(q) {
			i += 2
			continue
		}
		if q[i] == '\'' {
			if i+1 < len(q) && q[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1, nil
		}
		i++
	}
	return 0, fmt.Errorf("query has an unterminated string literal")
}

func scanPostgresQueryTokens(q string) ([]string, error) {
	var tokens []string
	i := 0
	for i < len(q) {
		ch := q[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '\f' || ch == '\v':
			i++
		case ch == '-' && i+1 < len(q) && q[i+1] == '-':
			i += 2
			for i < len(q) && q[i] != '\n' {
				i++
			}
		case ch == '/' && i+1 < len(q) && q[i+1] == '*':
			depth := 1
			i += 2
			for i < len(q) && depth > 0 {
				if i+1 < len(q) && q[i] == '/' && q[i+1] == '*' {
					depth++
					i += 2
				} else if i+1 < len(q) && q[i] == '*' && q[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			if depth != 0 {
				return nil, fmt.Errorf("query has an unterminated block comment")
			}
		case ch == '\'':
			next, err := skipPostgresSingleQuoted(q, i, false)
			if err != nil {
				return nil, err
			}
			i = next
		case (ch == 'e' || ch == 'E') && i+1 < len(q) && q[i+1] == '\'':
			next, err := skipPostgresSingleQuoted(q, i+1, true)
			if err != nil {
				return nil, err
			}
			i = next
		case ch == '"':
			i++
			closed := false
			for i < len(q) {
				if q[i] == '"' {
					if i+1 < len(q) && q[i+1] == '"' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("query has an unterminated quoted identifier")
			}
		case ch == '$':
			tagEnd := i + 1
			for tagEnd < len(q) && ((q[tagEnd] >= 'A' && q[tagEnd] <= 'Z') || (q[tagEnd] >= 'a' && q[tagEnd] <= 'z') || (q[tagEnd] >= '0' && q[tagEnd] <= '9') || q[tagEnd] == '_') {
				tagEnd++
			}
			if tagEnd < len(q) && q[tagEnd] == '$' {
				delim := q[i : tagEnd+1]
				closeIdx := strings.Index(q[tagEnd+1:], delim)
				if closeIdx < 0 {
					return nil, fmt.Errorf("query has an unterminated dollar-quoted string")
				}
				i = tagEnd + 1 + closeIdx + len(delim)
			} else {
				i++
			}
		case ch == ';':
			return nil, fmt.Errorf("query must be a single statement (semicolons/multiple statements are rejected)")
		case (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || ch == '_':
			start := i
			i++
			for i < len(q) && ((q[i] >= 'A' && q[i] <= 'Z') || (q[i] >= 'a' && q[i] <= 'z') || (q[i] >= '0' && q[i] <= '9') || q[i] == '_' || q[i] == '$') {
				i++
			}
			tokens = append(tokens, q[start:i])
		case ch >= '0' && ch <= '9':
			i++
			for i < len(q) && ((q[i] >= '0' && q[i] <= '9') || q[i] == '.') {
				i++
			}
		default:
			i++
		}
	}
	return tokens, nil
}

// ---- query execution and introspection ----

// PostgresQueryOptions bounds one query result. Zero values use the hard
// daemon caps.
type PostgresQueryOptions struct {
	MaxRows  int
	MaxBytes int64
}

// PostgresQueryResult is one bounded, typed result set.
type PostgresQueryResult struct {
	Schema     PostgresSchema
	Rows       [][]PostgresValue
	CommandTag string
}

func encodePostgresParams(params []PostgresValue) ([][]byte, []bool, error) {
	if len(params) > maxPostgresBindParams {
		return nil, nil, postgresConfigError(fmt.Sprintf("at most %d query parameters are supported", maxPostgresBindParams))
	}
	encoded := make([][]byte, len(params))
	nulls := make([]bool, len(params))
	for i, p := range params {
		if err := ValidatePostgresValue(p); err != nil {
			return nil, nil, postgresConfigError(fmt.Sprintf("parameter %d: %v", i+1, err))
		}
		if p.Type == PostgresTypeNull {
			nulls[i] = true
			continue
		}
		switch p.Type {
		case PostgresTypeBytes:
			raw, err := hex.DecodeString(p.Value)
			if err != nil {
				return nil, nil, postgresConfigError(fmt.Sprintf("parameter %d has invalid bytes", i+1))
			}
			encoded[i] = append([]byte(`\x`), []byte(hex.EncodeToString(raw))...)
		default:
			encoded[i] = []byte(p.Value)
		}
	}
	return encoded, nulls, nil
}

func buildPostgresExtendedQuery(query string, encoded [][]byte, nulls []bool, introspectOnly bool) []byte {
	var buf []byte
	// Parse (unnamed statement).
	var parse []byte
	parse = appendCString(parse, "")
	parse = appendCString(parse, query)
	if introspectOnly {
		parse = binary.BigEndian.AppendUint16(parse, 0)
	} else {
		parse = binary.BigEndian.AppendUint16(parse, uint16(len(encoded)))
		for range encoded {
			parse = binary.BigEndian.AppendUint32(parse, 0) // let server infer $N types
		}
	}
	buf = append(buf, postgresFrontendMessage('P', parse)...)
	if introspectOnly {
		// Describe statement.
		buf = append(buf, postgresFrontendMessage('D', append([]byte{'S'}, appendCString(nil, "")...))...)
		buf = append(buf, postgresFrontendMessage('S', nil)...)
		return buf
	}
	// Bind (unnamed portal -> unnamed statement, all text formats).
	var bind []byte
	bind = appendCString(bind, "")                // portal
	bind = appendCString(bind, "")                // statement
	bind = binary.BigEndian.AppendUint16(bind, 0) // no parameter format codes => all text
	bind = binary.BigEndian.AppendUint16(bind, uint16(len(encoded)))
	for i, data := range encoded {
		if nulls[i] {
			bind = binary.BigEndian.AppendUint32(bind, 0xffffffff)
			continue
		}
		bind = binary.BigEndian.AppendUint32(bind, uint32(len(data)))
		bind = append(bind, data...)
	}
	bind = binary.BigEndian.AppendUint16(bind, 0) // no result format codes => all text
	buf = append(buf, postgresFrontendMessage('B', bind)...)
	// Describe portal, Execute, Sync.
	buf = append(buf, postgresFrontendMessage('D', append([]byte{'P'}, appendCString(nil, "")...))...)
	var exec []byte
	exec = appendCString(exec, "")
	exec = binary.BigEndian.AppendUint32(exec, 0)
	buf = append(buf, postgresFrontendMessage('E', exec)...)
	buf = append(buf, postgresFrontendMessage('S', nil)...)
	return buf
}

func (c *PostgresClient) ensureReadOnlyTxLocked(ctx context.Context) error {
	if c.txAborted {
		if _, err := c.simpleQueryLocked(ctx, "ROLLBACK"); err != nil {
			return err
		}
	}
	if !c.txActive {
		if _, err := c.simpleQueryLocked(ctx, "BEGIN TRANSACTION READ ONLY"); err != nil {
			return err
		}
		if !c.txActive {
			return &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL did not start a read-only transaction", Retryable: false}
		}
		if _, err := c.simpleQueryLocked(ctx, "SET LOCAL TIME ZONE 'UTC'"); err != nil {
			return err
		}
		if !c.txActive {
			return &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL read-only transaction was not preserved", Retryable: false}
		}
	}
	return nil
}

// BeginSnapshotReadOnly replaces the connection's read-only transaction with
// a REPEATABLE READ read-only transaction so a multi-statement extraction
// observes one consistent snapshot. The caller must not rely on a prior
// snapshot's state after this call.
func (c *PostgresClient) BeginSnapshotReadOnly(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.requireConnectedLocked(); err != nil {
		return err
	}
	if c.txActive || c.txAborted {
		if _, err := c.simpleQueryLocked(ctx, "ROLLBACK"); err != nil {
			return err
		}
	}
	if _, err := c.simpleQueryLocked(ctx, "BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY"); err != nil {
		return err
	}
	if !c.txActive {
		return &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL did not start a snapshot read-only transaction", Retryable: false}
	}
	if _, err := c.simpleQueryLocked(ctx, "SET LOCAL TIME ZONE 'UTC'"); err != nil {
		return err
	}
	if !c.txActive {
		return &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL snapshot read-only transaction was not preserved", Retryable: false}
	}
	return nil
}

// Query executes one validated read-only SELECT/WITH statement inside the
// read-only transaction, binding typed parameters through the extended query
// protocol and returning canonical typed rows. Limits exceeding MaxRows or
// MaxBytes fail with bounds_exceeded and close the connection.
func (c *PostgresClient) Query(ctx context.Context, query string, params []PostgresValue, opts PostgresQueryOptions) (PostgresQueryResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.requireConnectedLocked(); err != nil {
		return PostgresQueryResult{}, err
	}
	if err := ValidatePostgresQuery(query); err != nil {
		return PostgresQueryResult{}, err
	}
	if opts.MaxRows < 0 || opts.MaxRows > HardMaxObjects {
		return PostgresQueryResult{}, postgresConfigError(fmt.Sprintf("MaxRows must be between 1 and %d", HardMaxObjects))
	}
	if opts.MaxBytes < 0 || opts.MaxBytes > HardMaxBytes {
		return PostgresQueryResult{}, postgresConfigError(fmt.Sprintf("MaxBytes must be between 1 and %d", int64(HardMaxBytes)))
	}
	if opts.MaxRows == 0 {
		opts.MaxRows = HardMaxObjects
	}
	if opts.MaxBytes == 0 {
		opts.MaxBytes = HardMaxBytes
	}
	encoded, nulls, err := encodePostgresParams(params)
	if err != nil {
		return PostgresQueryResult{}, err
	}
	if err := c.ensureReadOnlyTxLocked(ctx); err != nil {
		return PostgresQueryResult{}, err
	}
	opCtx, cleanup := c.beginOpLocked(ctx, c.cfg.StatementTimeout)
	defer cleanup()

	msg := buildPostgresExtendedQuery(query, encoded, nulls, false)
	if err := c.writeFrontendLocked(opCtx, msg); err != nil {
		c.dropConnLocked()
		return PostgresQueryResult{}, err
	}

	var result PostgresQueryResult
	result.Schema = PostgresSchema{Columns: []PostgresColumn{}}
	result.Rows = [][]PostgresValue{}
	var columns []PostgresColumn
	haveColumns := false
	var totalBytes int64
	var serverErr *PostgresError
	var status byte
	gotReady := false

	for !gotReady {
		typ, payloadLen, err := c.readHeaderLocked()
		if err != nil {
			c.dropConnLocked()
			return PostgresQueryResult{}, c.ioErrorLocked(opCtx, err, "query")
		}
		payloadCap := maxPostgresControlMessageBytes
		if typ == 'D' && serverErr == nil {
			overhead := int64(2)
			if haveColumns {
				overhead += int64(4 * len(columns))
			}
			remaining := opts.MaxBytes - totalBytes
			if remaining < 0 {
				remaining = 0
			}
			rowCap := remaining + overhead
			if payloadLen > rowCap {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "bounds_exceeded", Message: fmt.Sprintf("PostgreSQL query exceeded maxBytes (%d)", opts.MaxBytes), Retryable: false}
			}
			if payloadLen > maxPostgresRowMessageBytes {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "bounds_exceeded", Message: fmt.Sprintf("PostgreSQL row exceeds the client message limit (%d bytes)", maxPostgresRowMessageBytes), Retryable: false}
			}
			payloadCap = payloadLen
		}
		payload, err := c.readPayloadLocked(payloadLen, payloadCap)
		if err != nil {
			c.dropConnLocked()
			return PostgresQueryResult{}, c.ioErrorLocked(opCtx, err, "query")
		}
		if serverErr != nil {
			if typ == 'Z' {
				if len(payload) != 1 {
					c.dropConnLocked()
					return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL ReadyForQuery message", Retryable: false}
				}
				status = payload[0]
				gotReady = true
			}
			continue
		}
		switch typ {
		case 'E':
			serverErr = c.parseErrorResponseLocked(payload)
		case 'T':
			if haveColumns {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: "duplicate PostgreSQL RowDescription", Retryable: true}
			}
			cols, err := parsePostgresRowDescription(payload)
			if err != nil {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: c.redact("invalid PostgreSQL RowDescription: " + err.Error()), Retryable: true}
			}
			if len(cols) == 0 {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL query returned no result columns", Retryable: false}
			}
			columns = cols
			result.Schema.Columns = cols
			haveColumns = true
		case 'D':
			if !haveColumns {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL DataRow arrived before RowDescription", Retryable: true}
			}
			if len(result.Rows)+1 > opts.MaxRows {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "bounds_exceeded", Message: fmt.Sprintf("PostgreSQL query exceeded maxRows (%d)", opts.MaxRows), Retryable: false}
			}
			row, bytesRead, err := parsePostgresDataRow(payload, columns)
			if err != nil {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: c.redact("invalid PostgreSQL row value: " + err.Error()), Retryable: true}
			}
			totalBytes += bytesRead
			if totalBytes > opts.MaxBytes {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "bounds_exceeded", Message: fmt.Sprintf("PostgreSQL query exceeded maxBytes (%d)", opts.MaxBytes), Retryable: false}
			}
			result.Rows = append(result.Rows, row)
		case 'C':
			result.CommandTag = parseCStringPrefix(payload)
		case 'S':
			if name, val, err := parsePostgresParameterStatus(payload); err == nil {
				c.serverParams[name] = val
			}
		case 'N', 'A':
			// Ignore notices/notifications.
		case '1', '2', '3', 't', 'n', 'I':
			// ParseComplete, BindComplete, CloseComplete, ParameterDescription, NoData, EmptyQueryResponse.
		case 'Z':
			if len(payload) != 1 {
				c.dropConnLocked()
				return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL ReadyForQuery message", Retryable: false}
			}
			status = payload[0]
			gotReady = true
		default:
			c.dropConnLocked()
			return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: fmt.Sprintf("unexpected PostgreSQL message type %q", string(typ)), Retryable: true}
		}
	}

	if err := c.observeReadyStatusLocked(status); err != nil {
		c.dropConnLocked()
		return PostgresQueryResult{}, err
	}
	if serverErr != nil {
		return PostgresQueryResult{}, serverErr
	}
	if !haveColumns {
		return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL query returned no row description", Retryable: false}
	}
	if !c.txActive || c.txAborted {
		return PostgresQueryResult{}, &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL read-only transaction was not preserved", Retryable: false}
	}
	return result, nil
}

// IntrospectSchema parses and describes the configured query inside the
// read-only transaction without executing it, returning the result columns
// and canonical schema fingerprint metadata.
func (c *PostgresClient) IntrospectSchema(ctx context.Context, query string) (PostgresSchema, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.requireConnectedLocked(); err != nil {
		return PostgresSchema{}, err
	}
	if err := ValidatePostgresQuery(query); err != nil {
		return PostgresSchema{}, err
	}
	if err := c.ensureReadOnlyTxLocked(ctx); err != nil {
		return PostgresSchema{}, err
	}
	opCtx, cleanup := c.beginOpLocked(ctx, c.cfg.StatementTimeout)
	defer cleanup()

	msg := buildPostgresExtendedQuery(query, nil, nil, true)
	if err := c.writeFrontendLocked(opCtx, msg); err != nil {
		c.dropConnLocked()
		return PostgresSchema{}, err
	}
	var columns []PostgresColumn
	haveColumns := false
	var serverErr *PostgresError
	var status byte
	gotReady := false
	for !gotReady {
		typ, payload, err := c.readBackendControlMessageLocked(opCtx, "schema introspection")
		if err != nil {
			return PostgresSchema{}, err
		}
		if serverErr != nil {
			if typ == 'Z' {
				if len(payload) != 1 {
					c.dropConnLocked()
					return PostgresSchema{}, &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL ReadyForQuery message", Retryable: false}
				}
				status = payload[0]
				gotReady = true
			}
			continue
		}
		switch typ {
		case 'E':
			serverErr = c.parseErrorResponseLocked(payload)
		case 'T':
			cols, err := parsePostgresRowDescription(payload)
			if err != nil {
				c.dropConnLocked()
				return PostgresSchema{}, &PostgresError{Code: "source_inconsistent", Message: c.redact("invalid PostgreSQL RowDescription: " + err.Error()), Retryable: true}
			}
			columns = cols
			haveColumns = true
		case 'n':
			// NoData: query produces no result columns.
		case 't':
			// ParameterDescription; parameter count is validated by the server.
		case '1', 'S', 'N', 'A':
			if typ == 'S' {
				if name, val, err := parsePostgresParameterStatus(payload); err == nil {
					c.serverParams[name] = val
				}
			}
		case 'Z':
			if len(payload) != 1 {
				c.dropConnLocked()
				return PostgresSchema{}, &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL ReadyForQuery message", Retryable: false}
			}
			status = payload[0]
			gotReady = true
		default:
			c.dropConnLocked()
			return PostgresSchema{}, &PostgresError{Code: "source_inconsistent", Message: fmt.Sprintf("unexpected PostgreSQL message type %q", string(typ)), Retryable: true}
		}
	}
	if err := c.observeReadyStatusLocked(status); err != nil {
		c.dropConnLocked()
		return PostgresSchema{}, err
	}
	if serverErr != nil {
		return PostgresSchema{}, serverErr
	}
	if !haveColumns || len(columns) == 0 {
		return PostgresSchema{}, &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL query returned no result columns", Retryable: false}
	}
	if !c.txActive || c.txAborted {
		return PostgresSchema{}, &PostgresError{Code: "source_inconsistent", Message: "PostgreSQL read-only transaction was not preserved", Retryable: false}
	}
	return PostgresSchema{Columns: columns}, nil
}
