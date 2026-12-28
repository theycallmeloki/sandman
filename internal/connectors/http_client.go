package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

const (
	httpProviderName            = "http"
	defaultHTTPMaxResponseBytes = int64(64 << 20)
	defaultHTTPRequestTimeout   = 30 * time.Second
	defaultHTTPPageSize         = 100

	maxHTTPURLLength      = 4096
	maxHTTPHeaderCount    = 64
	maxHTTPHeaderNameLen  = 128
	maxHTTPHeaderValueLen = 4096
	maxHTTPLinkLength     = 4096
	maxHTTPJSONPathLength = 512
	maxHTTPJSONPathDepth  = 32
	maxHTTPErrorBodyBytes = int64(64 << 10)
	maxHTTPFieldNameLen   = 128
	maxHTTPCursorLen      = 512
)

// HTTPRetryPolicy bounds transport/page retries within one HTTP API call.
type HTTPRetryPolicy struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// HTTPAuthConfig is the validated, non-secret authentication configuration.
// Credential values are supplied separately as resolved attempt credentials.
type HTTPAuthConfig struct {
	Type     string // bearer | basic | header | none
	Header   string
	Username string
}

// HTTPPaginationConfig selects how subsequent pages are requested.
type HTTPPaginationConfig struct {
	Mode        string // none | page | cursor | link
	PageParam   string
	CursorParam string
	SizeParam   string
	PageSize    int
	StartPage   int
	NextPath    string
}

// HTTPMappingConfig selects records and maps JSON fields from each record.
type HTTPMappingConfig struct {
	ItemsPath   string
	IDPath      string
	DeletedPath string
	Fields      map[string]string
}

// HTTPIncrementalConfig configures high-water cursor polling.
type HTTPIncrementalConfig struct {
	CursorPath    string
	CursorParam   string
	InitialCursor string
}

// HTTPConfig is the validated, non-secret source configuration for one HTTP
// API connector. Resolved credentials and secret values never live here.
type HTTPConfig struct {
	URL               string
	Method            string
	Headers           map[string]string
	AllowInsecureHTTP bool
	Auth              HTTPAuthConfig
	Pagination        HTTPPaginationConfig
	Mapping           HTTPMappingConfig
	Incremental       HTTPIncrementalConfig
	RequestTimeout    time.Duration
	MaxResponseBytes  int64
	Retry             HTTPRetryPolicy
	SourceFingerprint string
}

// HTTPConfigFromConnector derives and validates an HTTPConfig from a
// connector declaration, applying documented schema defaults.
func HTTPConfigFromConnector(decl client.Connector) (HTTPConfig, error) {
	if decl.Source.Type != httpProviderName {
		return HTTPConfig{}, httpConfigError(fmt.Sprintf("connector source type %q is not http", decl.Source.Type))
	}
	src := decl.Source
	cfg := HTTPConfig{
		URL:               src.URL,
		Method:            src.Method,
		Headers:           map[string]string{},
		AllowInsecureHTTP: src.AllowInsecureHTTP,
		MaxResponseBytes:  src.MaxResponseBytes,
		Retry: HTTPRetryPolicy{
			MaxAttempts:    1,
			InitialBackoff: time.Second,
			MaxBackoff:     time.Minute,
		},
		SourceFingerprint: httpSourceFingerprint(src),
	}
	if src.Mapping != nil {
		cfg.Mapping = HTTPMappingConfig{
			ItemsPath:   src.Mapping.ItemsPath,
			IDPath:      src.Mapping.IDPath,
			DeletedPath: src.Mapping.DeletedPath,
		}
		if len(src.Mapping.Fields) > 0 {
			cfg.Mapping.Fields = map[string]string{}
			for k, v := range src.Mapping.Fields {
				cfg.Mapping.Fields[k] = v
			}
		}
	}
	for k, v := range src.Headers {
		cfg.Headers[k] = v
	}
	if src.Auth != nil {
		switch src.Auth.Type {
		case "bearer":
			if src.Auth.Token == nil || strings.TrimSpace(src.Auth.Token.SecretRef) == "" {
				return HTTPConfig{}, httpConfigError("HTTP auth token secret reference is required")
			}
			if src.Auth.Header != "" || src.Auth.Username != "" || src.Auth.Password != nil {
				return HTTPConfig{}, httpConfigError("auth.type=bearer accepts only a secret token reference")
			}
		case "header":
			if src.Auth.Token == nil || strings.TrimSpace(src.Auth.Token.SecretRef) == "" {
				return HTTPConfig{}, httpConfigError("HTTP auth token secret reference is required")
			}
			if src.Auth.Username != "" || src.Auth.Password != nil {
				return HTTPConfig{}, httpConfigError("auth.type=header accepts only header and a secret token reference")
			}
		case "basic":
			if strings.TrimSpace(src.Auth.Username) == "" {
				return HTTPConfig{}, httpConfigError("HTTP basic auth username is required")
			}
			if src.Auth.Password == nil || strings.TrimSpace(src.Auth.Password.SecretRef) == "" {
				return HTTPConfig{}, httpConfigError("HTTP basic auth password secret reference is required")
			}
			if src.Auth.Header != "" || src.Auth.Token != nil {
				return HTTPConfig{}, httpConfigError("auth.type=basic accepts only username and a secret password reference")
			}
		case "none", "":
			if src.Auth.Header != "" || src.Auth.Username != "" || src.Auth.Token != nil || src.Auth.Password != nil {
				return HTTPConfig{}, httpConfigError("auth.type=none must not declare auth header, username, token, or password")
			}
		default:
			return HTTPConfig{}, httpConfigError(fmt.Sprintf("invalid auth.type %q; allowed: bearer, basic, header, none", src.Auth.Type))
		}
		cfg.Auth = HTTPAuthConfig{Type: src.Auth.Type, Header: src.Auth.Header, Username: src.Auth.Username}
	} else {
		cfg.Auth.Type = "none"
	}
	if src.Pagination != nil {
		cfg.Pagination = HTTPPaginationConfig{
			Mode:        src.Pagination.Mode,
			PageParam:   src.Pagination.PageParam,
			CursorParam: src.Pagination.CursorParam,
			SizeParam:   src.Pagination.SizeParam,
			PageSize:    src.Pagination.PageSize,
			StartPage:   src.Pagination.StartPage,
			NextPath:    src.Pagination.NextPath,
		}
	}
	if src.Incremental != nil {
		cfg.Incremental = HTTPIncrementalConfig{
			CursorPath:    src.Incremental.CursorPath,
			CursorParam:   src.Incremental.CursorParam,
			InitialCursor: src.Incremental.InitialCursor,
		}
	}
	if src.RequestTimeout != "" {
		d, err := time.ParseDuration(src.RequestTimeout)
		if err != nil {
			return HTTPConfig{}, httpConfigError(fmt.Sprintf("invalid source.requestTimeout %q", src.RequestTimeout))
		}
		cfg.RequestTimeout = d
	}
	if decl.Policy != nil {
		if decl.Policy.Retry.MaxAttempts > 0 {
			cfg.Retry.MaxAttempts = decl.Policy.Retry.MaxAttempts
		}
		if decl.Policy.Retry.InitialBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.InitialBackoff)
			if err != nil || d <= 0 {
				return HTTPConfig{}, httpConfigError("policy.retry.initialBackoff must be a positive duration")
			}
			cfg.Retry.InitialBackoff = d
		}
		if decl.Policy.Retry.MaxBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.MaxBackoff)
			if err != nil || d <= 0 {
				return HTTPConfig{}, httpConfigError("policy.retry.maxBackoff must be a positive duration")
			}
			cfg.Retry.MaxBackoff = d
		}
	}
	applyHTTPConfigDefaults(&cfg)
	if err := cfg.Validate(); err != nil {
		return HTTPConfig{}, err
	}
	return cfg, nil
}

func httpSourceFingerprint(src client.ConnectorSource) string {
	b, err := json.Marshal(src)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func applyHTTPConfigDefaults(cfg *HTTPConfig) {
	if cfg.Method == "" {
		cfg.Method = http.MethodGet
	}
	if cfg.Auth.Type == "" {
		cfg.Auth.Type = "none"
	}
	if cfg.Headers == nil {
		cfg.Headers = map[string]string{}
	}
	if cfg.Pagination.Mode == "" {
		cfg.Pagination.Mode = "none"
	}
	if cfg.Pagination.PageParam == "" {
		cfg.Pagination.PageParam = "page"
	}
	if cfg.Pagination.CursorParam == "" {
		cfg.Pagination.CursorParam = "cursor"
	}
	if cfg.Pagination.Mode == "page" && cfg.Pagination.SizeParam == "" {
		cfg.Pagination.SizeParam = "limit"
	}
	if cfg.Pagination.PageSize == 0 {
		cfg.Pagination.PageSize = defaultHTTPPageSize
	}
	if cfg.Pagination.StartPage == 0 {
		cfg.Pagination.StartPage = 1
	}
	if cfg.Mapping.IDPath == "" {
		cfg.Mapping.IDPath = "id"
	}
	if cfg.Incremental.CursorPath != "" && cfg.Incremental.CursorParam == "" {
		cfg.Incremental.CursorParam = "since"
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = defaultHTTPRequestTimeout
	}
	if cfg.MaxResponseBytes == 0 {
		cfg.MaxResponseBytes = defaultHTTPMaxResponseBytes
	}
	if cfg.Retry.MaxAttempts <= 0 {
		cfg.Retry.MaxAttempts = 1
	}
	if cfg.Retry.InitialBackoff <= 0 {
		cfg.Retry.InitialBackoff = 50 * time.Millisecond
	}
	if cfg.Retry.MaxBackoff <= 0 {
		cfg.Retry.MaxBackoff = time.Minute
	}
	if cfg.Retry.InitialBackoff > cfg.Retry.MaxBackoff {
		cfg.Retry.InitialBackoff = cfg.Retry.MaxBackoff
	}
}

func httpConfigError(message string) *HTTPError {
	return &HTTPError{Code: DiagInvalidConnector, Message: message, Retryable: false}
}

var (
	httpHeaderNameRE   = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
	httpQueryParamRE   = regexp.MustCompile(`^[A-Za-z0-9_.\-\[\]]+$`)
	httpJSONPathKeyRE  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	httpLinkHeaderRE   = regexp.MustCompile(`<([^>]*)>([^,]*)`)
	httpSensitiveParam = map[string]bool{
		"token": true, "access_token": true, "refresh_token": true,
		"api_key": true, "apikey": true, "key": true, "password": true,
		"passwd": true, "secret": true, "auth": true, "authorization": true,
		"signature": true, "sig": true,
	}
	httpSecretHeaders = map[string]bool{
		"authorization": true, "proxy-authorization": true, "cookie": true,
		"set-cookie": true, "x-api-key": true, "api-key": true,
		"x-auth-token": true, "x-access-token": true, "x-secret": true,
	}
	httpReservedAuthHeaders = map[string]bool{
		"authorization": true, "proxy-authorization": true, "cookie": true,
		"set-cookie": true, "host": true, "content-length": true,
		"transfer-encoding": true, "connection": true,
	}
	httpReservedStaticHeaders = map[string]bool{
		"host": true, "content-length": true, "transfer-encoding": true,
		"connection": true, "if-none-match": true, "if-modified-since": true,
		"if-match": true, "if-unmodified-since": true,
	}
)

func validateHTTPURL(raw string, allowInsecure bool) (code, msg string) {
	if len(raw) == 0 {
		return DiagInvalidConnector, "source.url is required"
	}
	if len(raw) > maxHTTPURLLength {
		return DiagInvalidValue, fmt.Sprintf("source.url is %d bytes; the limit is %d", len(raw), maxHTTPURLLength)
	}
	if strings.ContainsAny(raw, "\r\n\x00\t ") {
		return DiagInvalidValue, "source.url must not contain whitespace or control characters"
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Hostname() == "" {
		return DiagInvalidValue, "source.url must be an absolute URL with a host"
	}
	if u.User != nil {
		return DiagSecretValue, "source.url must not embed credentials in URL userinfo; use secret-referenced auth"
	}
	if u.Fragment != "" {
		return DiagInvalidValue, "source.url must not include a fragment"
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return DiagInvalidValue, "source.url has an invalid query string"
	}
	for key := range q {
		if httpSensitiveParam[strings.ToLower(strings.TrimSpace(key))] {
			return DiagSecretValue, fmt.Sprintf("source.url query parameter %q looks like a credential; use secret-referenced auth", key)
		}
	}
	host := u.Hostname()
	if isForbiddenHost(host) {
		return DiagInvalidValue, fmt.Sprintf("source.url host %q is a link-local/cloud metadata address and is refused", host)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowInsecure {
			return DiagInvalidValue, "plaintext http source.url requires allowInsecureHttp: true"
		}
		if !isLoopbackHost(host) && host != "localhost" {
			return DiagInvalidValue, "allowInsecureHttp permits plaintext HTTP only for loopback endpoints"
		}
	default:
		return DiagInvalidValue, "source.url must use https:// (or explicit loopback http with allowInsecureHttp: true)"
	}
	return "", ""
}

func validateHTTPStaticHeader(name, value string) (code, msg string) {
	if len(name) == 0 || len(name) > maxHTTPHeaderNameLen || !httpHeaderNameRE.MatchString(name) {
		return DiagInvalidValue, fmt.Sprintf("invalid header name %q", name)
	}
	lower := strings.ToLower(name)
	if httpSecretHeaders[lower] {
		return DiagSecretValue, fmt.Sprintf("header %q must be configured through secret-referenced source.auth, not literal source.headers", name)
	}
	if httpReservedStaticHeaders[lower] {
		return DiagInvalidValue, fmt.Sprintf("header %q is managed by the connector and cannot be set in source.headers", name)
	}
	if len(value) > maxHTTPHeaderValueLen || strings.ContainsAny(value, "\r\n\x00") {
		return DiagInvalidValue, fmt.Sprintf("invalid value for header %q: at most %d characters without control characters", name, maxHTTPHeaderValueLen)
	}
	return "", ""
}

func validateHTTPAuthHeaderName(name string) (code, msg string) {
	if name == "" {
		return DiagInvalidConnector, "auth.header is required for auth.type=header"
	}
	if len(name) > maxHTTPHeaderNameLen || !httpHeaderNameRE.MatchString(name) {
		return DiagInvalidValue, fmt.Sprintf("invalid auth.header name %q", name)
	}
	lower := strings.ToLower(name)
	if httpReservedAuthHeaders[lower] {
		return DiagInvalidValue, fmt.Sprintf("auth.header %q is reserved; use auth.type=bearer or basic for standard authentication headers", name)
	}
	return "", ""
}

func validateHTTPQueryParamName(name string) (code, msg string) {
	if name == "" || len(name) > maxHTTPHeaderNameLen || !httpQueryParamRE.MatchString(name) {
		return DiagInvalidValue, fmt.Sprintf("invalid query parameter name %q", name)
	}
	return "", ""
}

func validateHTTPMappedFieldName(name string) (code, msg string) {
	if name == "" || len(name) > maxHTTPFieldNameLen || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\r\n\x00") {
		return DiagInvalidValue, fmt.Sprintf("invalid mapped field name %q", name)
	}
	return "", ""
}

// jsonPathSegment is one key or array-index step of the bounded JSON path
// subset supported by HTTP mapping/incremental/pagination configuration.
type jsonPathSegment struct {
	key     string
	index   int
	isIndex bool
}

func validateJSONPath(path string) error {
	_, err := parseJSONPath(path)
	return err
}

func parseJSONPath(path string) ([]jsonPathSegment, error) {
	if path == "" {
		return nil, fmt.Errorf("JSON path must not be empty")
	}
	if len(path) > maxHTTPJSONPathLength {
		return nil, fmt.Errorf("JSON path is %d bytes; the limit is %d", len(path), maxHTTPJSONPathLength)
	}
	if strings.ContainsAny(path, "\r\n\x00\t ") {
		return nil, fmt.Errorf("JSON path must not contain whitespace or control characters")
	}
	if path == "$" {
		return nil, nil
	}
	i := 0
	if path[0] == '$' {
		i = 1
	}
	var segs []jsonPathSegment
	first := true
	for i < len(path) {
		if len(segs) >= maxHTTPJSONPathDepth {
			return nil, fmt.Errorf("JSON path exceeds %d segments", maxHTTPJSONPathDepth)
		}
		switch path[i] {
		case '.':
			i++
			if i >= len(path) {
				return nil, fmt.Errorf("JSON path has an empty segment")
			}
			start := i
			for i < len(path) && path[i] != '.' && path[i] != '[' {
				i++
			}
			key := path[start:i]
			if key == "" || !httpJSONPathKeyRE.MatchString(key) {
				return nil, fmt.Errorf("JSON path segment %q is invalid (use letters, digits, '_', or '-')", key)
			}
			segs = append(segs, jsonPathSegment{key: key})
		case '[':
			i++
			start := i
			for i < len(path) && path[i] >= '0' && path[i] <= '9' {
				i++
			}
			if i == start || i >= len(path) || path[i] != ']' {
				return nil, fmt.Errorf("JSON path has an invalid array index")
			}
			n, err := strconv.Atoi(path[start:i])
			if err != nil || n < 0 {
				return nil, fmt.Errorf("JSON path has an invalid array index")
			}
			i++
			segs = append(segs, jsonPathSegment{index: n, isIndex: true})
		default:
			if !first || path[0] == '$' {
				return nil, fmt.Errorf("JSON path must use '.' or '[' between segments")
			}
			start := i
			for i < len(path) && path[i] != '.' && path[i] != '[' {
				i++
			}
			key := path[start:i]
			if key == "" || !httpJSONPathKeyRE.MatchString(key) {
				return nil, fmt.Errorf("JSON path segment %q is invalid (use letters, digits, '_', or '-')", key)
			}
			segs = append(segs, jsonPathSegment{key: key})
		}
		first = false
	}
	return segs, nil
}

func jsonPathLookup(v any, path string) (any, bool) {
	segs, err := parseJSONPath(path)
	if err != nil {
		return nil, false
	}
	cur := v
	for _, seg := range segs {
		if seg.isIndex {
			arr, ok := cur.([]any)
			if !ok || seg.index < 0 || seg.index >= len(arr) {
				return nil, false
			}
			cur = arr[seg.index]
			continue
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, ok := m[seg.key]
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func jsonScalarString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case json.Number:
		return t.String(), true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case int:
		return strconv.Itoa(t), true
	case int64:
		return strconv.FormatInt(t, 10), true
	case bool:
		return strconv.FormatBool(t), true
	}
	return "", false
}

func compareHTTPCursors(a, b string) int {
	ta, erra := time.Parse(time.RFC3339Nano, a)
	tb, errb := time.Parse(time.RFC3339Nano, b)
	if erra == nil && errb == nil {
		if ta.Before(tb) {
			return -1
		}
		if ta.After(tb) {
			return 1
		}
		return 0
	}
	fa, errfa := strconv.ParseFloat(a, 64)
	fb, errfb := strconv.ParseFloat(b, 64)
	if errfa == nil && errfb == nil {
		if fa < fb {
			return -1
		}
		if fa > fb {
			return 1
		}
		return 0
	}
	return strings.Compare(a, b)
}

// HTTPError is a classified HTTP API failure. Code matches the ADR 0008
// error vocabulary; Message never contains credentials or response bodies.
type HTTPError struct {
	Code       string
	Message    string
	Retryable  bool
	StatusCode int
}

func (e *HTTPError) Error() string {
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
func (e *HTTPError) AdapterError() *AdapterError {
	if e == nil {
		return nil
	}
	return &AdapterError{Code: e.Code, Message: e.Message, Retryable: e.Retryable}
}

// Unwrap exposes the shared AdapterError classification.
func (e *HTTPError) Unwrap() error { return e.AdapterError() }

// HTTPClientOptions supplies testable time/transport dependencies.
type HTTPClientOptions struct {
	HTTPClient *http.Client
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
}

var errHTTPRedirectRefused = errors.New("http redirect refused")

type HTTPClient struct {
	cfg        HTTPConfig
	creds      Credentials
	httpClient *http.Client
	now        func() time.Time
	sleep      func(ctx context.Context, d time.Duration) error
}

func httpAPIHTTPClient(original *http.Client, allowInsecure bool) *http.Client {
	var c http.Client
	if original != nil {
		c = *original
	} else {
		if tr, ok := http.DefaultTransport.(*http.Transport); ok {
			c.Transport = tr.Clone()
		} else {
			c.Transport = http.DefaultTransport
		}
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) == 0 {
			return nil
		}
		if len(via) >= 5 {
			return errHTTPRedirectRefused
		}
		u := req.URL
		if u.User != nil || u.Fragment != "" {
			return errHTTPRedirectRefused
		}
		host := u.Hostname()
		if isForbiddenHost(host) {
			return errHTTPRedirectRefused
		}
		if u.Scheme == "https" {
		} else if u.Scheme == "http" && allowInsecure && (isLoopbackHost(host) || host == "localhost") {
		} else {
			return errHTTPRedirectRefused
		}
		first := via[0].URL
		if !strings.EqualFold(first.Scheme, u.Scheme) || !strings.EqualFold(first.Host, u.Host) {
			return errHTTPRedirectRefused
		}
		return nil
	}
	return &c
}

// NewHTTPClient validates config/credentials and builds a client. Missing or
// control-character credentials fail closed before any request.
func NewHTTPClient(cfg HTTPConfig, creds Credentials, opts HTTPClientOptions) (*HTTPClient, error) {
	applyHTTPConfigDefaults(&cfg)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if strings.ContainsAny(creds.HTTPToken, "\r\n\x00") || strings.ContainsAny(creds.HTTPPassword, "\r\n\x00") {
		return nil, &HTTPError{Code: "credentials_unavailable", Message: "HTTP auth credential contains invalid control characters", Retryable: false}
	}
	switch cfg.Auth.Type {
	case "bearer", "header":
		if creds.HTTPToken == "" {
			return nil, &HTTPError{Code: "credentials_unavailable", Message: "HTTP token credential is empty", Retryable: false}
		}
	case "basic":
		if creds.HTTPPassword == "" {
			return nil, &HTTPError{Code: "credentials_unavailable", Message: "HTTP password credential is empty", Retryable: false}
		}
	}
	c := &HTTPClient{
		cfg:   cfg,
		creds: creds,
		now:   opts.Now,
		sleep: opts.Sleep,
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.sleep == nil {
		c.sleep = sleepWithContext
	}
	c.httpClient = httpAPIHTTPClient(opts.HTTPClient, cfg.AllowInsecureHTTP)
	return c, nil
}

// NewHTTPClientFromConnector builds a client from a validated connector
// declaration using credentials resolved for one attempt.
func NewHTTPClientFromConnector(decl client.Connector, creds Credentials, opts HTTPClientOptions) (*HTTPClient, error) {
	cfg, err := HTTPConfigFromConnector(decl)
	if err != nil {
		return nil, err
	}
	return NewHTTPClient(cfg, creds, opts)
}

func (c *HTTPClient) Config() HTTPConfig { return c.cfg }

func (c *HTTPClient) redact(message string) string { return c.creds.Redact(message) }

// Validate checks configuration invariants for direct callers. The
// declaration schema performs the same checks during parsing.
func (c HTTPConfig) Validate() error {
	if code, msg := validateHTTPURL(c.URL, c.AllowInsecureHTTP); code != "" {
		return &HTTPError{Code: code, Message: msg, Retryable: false}
	}
	if c.Method != http.MethodGet && c.Method != http.MethodPost {
		return httpConfigError(fmt.Sprintf("invalid source.method %q; allowed: GET, POST", c.Method))
	}
	if len(c.Headers) > maxHTTPHeaderCount {
		return httpConfigError(fmt.Sprintf("at most %d headers are allowed in source.headers", maxHTTPHeaderCount))
	}
	for _, name := range sortedStringKeys(c.Headers) {
		if code, msg := validateHTTPStaticHeader(name, c.Headers[name]); code != "" {
			return &HTTPError{Code: code, Message: msg, Retryable: false}
		}
	}
	switch c.Auth.Type {
	case "none":
		if c.Auth.Header != "" || c.Auth.Username != "" {
			return httpConfigError("auth.type=none must not declare auth header or username")
		}
	case "bearer":
		if c.Auth.Header != "" || c.Auth.Username != "" {
			return httpConfigError("auth.type=bearer accepts only a secret token reference")
		}
	case "basic":
		if c.Auth.Username == "" || len(c.Auth.Username) > 256 || strings.ContainsAny(c.Auth.Username, "\r\n\x00") {
			return httpConfigError("auth.type=basic requires a valid username")
		}
		if c.Auth.Header != "" {
			return httpConfigError("auth.type=basic must not declare auth.header")
		}
	case "header":
		if code, msg := validateHTTPAuthHeaderName(c.Auth.Header); code != "" {
			return &HTTPError{Code: code, Message: msg, Retryable: false}
		}
		if c.Auth.Username != "" {
			return httpConfigError("auth.type=header must not declare auth.username")
		}
	default:
		return httpConfigError(fmt.Sprintf("invalid auth.type %q; allowed: bearer, basic, header, none", c.Auth.Type))
	}
	switch c.Pagination.Mode {
	case "none", "page", "cursor", "link":
	default:
		return httpConfigError(fmt.Sprintf("invalid pagination mode %q; allowed: none, page, cursor, link", c.Pagination.Mode))
	}
	for _, p := range []struct {
		name, value string
	}{
		{"pageParam", c.Pagination.PageParam},
		{"cursorParam", c.Pagination.CursorParam},
	} {
		if code, msg := validateHTTPQueryParamName(p.value); code != "" {
			return &HTTPError{Code: code, Message: msg, Retryable: false}
		}
	}
	if c.Pagination.SizeParam != "" {
		if code, msg := validateHTTPQueryParamName(c.Pagination.SizeParam); code != "" {
			return &HTTPError{Code: code, Message: msg, Retryable: false}
		}
	}
	if c.Pagination.PageSize < 1 || c.Pagination.PageSize > HardMaxObjects {
		return httpConfigError(fmt.Sprintf("pagination.pageSize must be between 1 and %d", HardMaxObjects))
	}
	if c.Pagination.StartPage < 1 || c.Pagination.StartPage > HardMaxPages {
		return httpConfigError(fmt.Sprintf("pagination.startPage must be between 1 and %d", HardMaxPages))
	}
	if c.Pagination.NextPath != "" {
		if err := validateJSONPath(c.Pagination.NextPath); err != nil {
			return httpConfigError("pagination.nextPath: " + err.Error())
		}
	}
	if c.Pagination.Mode == "cursor" && c.Pagination.NextPath == "" {
		return httpConfigError("pagination mode cursor requires nextPath")
	}
	if c.Mapping.ItemsPath != "" {
		if err := validateJSONPath(c.Mapping.ItemsPath); err != nil {
			return httpConfigError("mapping.itemsPath: " + err.Error())
		}
	}
	if err := validateJSONPath(c.Mapping.IDPath); err != nil {
		return httpConfigError("mapping.idPath: " + err.Error())
	}
	if c.Mapping.DeletedPath != "" {
		if err := validateJSONPath(c.Mapping.DeletedPath); err != nil {
			return httpConfigError("mapping.deletedPath: " + err.Error())
		}
	}
	if len(c.Mapping.Fields) > 64 {
		return httpConfigError("at most 64 mapped fields are allowed")
	}
	for _, field := range sortedStringKeys(c.Mapping.Fields) {
		if code, msg := validateHTTPMappedFieldName(field); code != "" {
			return &HTTPError{Code: code, Message: msg, Retryable: false}
		}
		if err := validateJSONPath(c.Mapping.Fields[field]); err != nil {
			return httpConfigError(fmt.Sprintf("mapping.fields.%s: %v", field, err))
		}
	}
	if c.Incremental.CursorPath != "" {
		if err := validateJSONPath(c.Incremental.CursorPath); err != nil {
			return httpConfigError("incremental.cursorPath: " + err.Error())
		}
		if code, msg := validateHTTPQueryParamName(c.Incremental.CursorParam); code != "" {
			return &HTTPError{Code: code, Message: msg, Retryable: false}
		}
		if len(c.Incremental.InitialCursor) > maxHTTPCursorLen || strings.ContainsAny(c.Incremental.InitialCursor, "\r\n\x00") {
			return httpConfigError("incremental.initialCursor must be at most 512 characters without control characters")
		}
		if (c.Pagination.Mode == "cursor" && c.Pagination.CursorParam == c.Incremental.CursorParam) ||
			(c.Pagination.Mode == "page" && c.Pagination.PageParam == c.Incremental.CursorParam) ||
			(c.Pagination.SizeParam != "" && c.Pagination.SizeParam == c.Incremental.CursorParam) {
			return httpConfigError("incremental.cursorParam must differ from pagination query parameters")
		}
	} else if c.Incremental.CursorParam != "" || c.Incremental.InitialCursor != "" {
		return httpConfigError("incremental.cursorPath is required when cursorParam or initialCursor is set")
	}
	if c.RequestTimeout <= 0 || c.RequestTimeout > maxRunTimeout {
		return httpConfigError("source.requestTimeout must be positive and at most 24h")
	}
	if c.MaxResponseBytes < 1 || c.MaxResponseBytes > HardMaxBytes {
		return httpConfigError(fmt.Sprintf("source.maxResponseBytes must be positive and at most %d", int64(HardMaxBytes)))
	}
	if c.Retry.MaxAttempts < 1 || c.Retry.MaxAttempts > 10 {
		return httpConfigError(fmt.Sprintf("retry.maxAttempts must be between 1 and 10, got %d", c.Retry.MaxAttempts))
	}
	if c.Retry.InitialBackoff <= 0 || c.Retry.MaxBackoff <= 0 || c.Retry.InitialBackoff > c.Retry.MaxBackoff || c.Retry.MaxBackoff > maxRunTimeout {
		return httpConfigError("retry backoff durations must be positive, ordered, and at most 24h")
	}
	if c.SourceFingerprint != "" && !isSHA256Hex(c.SourceFingerprint) {
		return httpConfigError("source fingerprint is invalid")
	}
	return nil
}

// HTTPPageRequest describes one page fetch.
type HTTPPageRequest struct {
	Page              int
	Cursor            string
	NextURL           string
	IncrementalCursor string
	Conditional       bool
	PriorETag         string
	PriorLastModified string
}

// HTTPPageResponse is one fetched page (or a 304 not-modified response).
type HTTPPageResponse struct {
	Body         []byte
	ETag         string
	LastModified string
	LinkHeader   string
	RequestURL   string
	NotModified  bool
}

func (c *HTTPClient) backoff(attempt int) time.Duration {
	d := c.cfg.Retry.InitialBackoff
	if d <= 0 {
		d = 50 * time.Millisecond
	}
	for i := 1; i < attempt; i++ {
		if d >= c.cfg.Retry.MaxBackoff/2 {
			return c.cfg.Retry.MaxBackoff
		}
		d *= 2
	}
	if c.cfg.Retry.MaxBackoff > 0 && d > c.cfg.Retry.MaxBackoff {
		d = c.cfg.Retry.MaxBackoff
	}
	return d
}

func parseHTTPRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if n, err := strconv.Atoi(header); err == nil {
		if n > 0 {
			return time.Duration(n) * time.Second
		}
		return 0
	}
	if t, err := http.ParseTime(header); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

func sanitizeHTTPValidator(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > maxHTTPCursorLen || strings.ContainsAny(v, "\r\n\x00") {
		return ""
	}
	return v
}

func (c *HTTPClient) classifyTransportError(ctx context.Context, reqCtx context.Context, err error) *HTTPError {
	if errors.Is(err, errHTTPRedirectRefused) {
		return &HTTPError{Code: "source_unreachable", Message: "HTTP source redirect was refused", Retryable: false}
	}
	if errors.Is(err, context.Canceled) {
		return &HTTPError{Code: "cancelled", Message: "HTTP source request cancelled", Retryable: false}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &HTTPError{Code: "source_timeout", Message: "HTTP source request timed out", Retryable: true}
	}
	if ctx != nil && ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &HTTPError{Code: "source_timeout", Message: "HTTP source request timed out", Retryable: true}
		}
		return &HTTPError{Code: "cancelled", Message: "HTTP source request cancelled", Retryable: false}
	}
	if reqCtx != nil && reqCtx.Err() != nil {
		return &HTTPError{Code: "source_timeout", Message: "HTTP source request timed out", Retryable: true}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &HTTPError{Code: "source_timeout", Message: "HTTP source request timed out", Retryable: true}
	}
	inner := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		inner = ue.Err.Error()
	}
	return &HTTPError{Code: "source_unreachable", Message: c.redact("HTTP source request failed: " + inner), Retryable: true}
}

func classifyHTTPStatus(status int) *HTTPError {
	base := fmt.Sprintf("HTTP source request failed (status %d)", status)
	mk := func(code, msg string, retry bool) *HTTPError {
		return &HTTPError{Code: code, Message: msg, Retryable: retry, StatusCode: status}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return mk("auth_failed", base, false)
	case status == http.StatusTooManyRequests:
		return mk("rate_limited", base, true)
	case status == http.StatusRequestTimeout:
		return mk("source_timeout", base, true)
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusUnprocessableEntity || status == http.StatusBadRequest:
		return mk(DiagInvalidConnector, base, false)
	case status == http.StatusNotModified:
		return mk("source_inconsistent", "HTTP source returned 304 Not Modified without a conditional request", false)
	case status == http.StatusConflict:
		return mk("source_inconsistent", base, true)
	case status >= 300 && status < 400:
		return mk("source_inconsistent", base, false)
	case status >= 500:
		return mk("source_unreachable", base, true)
	case status >= 400:
		return mk("source_inconsistent", base, false)
	default:
		return mk("source_unreachable", base, true)
	}
}

func (c *HTTPClient) buildPageURL(req HTTPPageRequest) (string, *url.URL, error) {
	var target *url.URL
	if req.NextURL != "" {
		base, err := url.Parse(c.cfg.URL)
		if err != nil {
			return "", nil, httpConfigError("invalid source.url")
		}
		next, err := base.Parse(req.NextURL)
		if err != nil {
			return "", nil, &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link is invalid", Retryable: true}
		}
		if next.User != nil || next.Fragment != "" || len(next.String()) > maxHTTPLinkLength || isForbiddenHost(next.Hostname()) {
			return "", nil, &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link is invalid or unsafe", Retryable: true}
		}
		if !strings.EqualFold(next.Scheme, base.Scheme) || !strings.EqualFold(next.Host, base.Host) {
			return "", nil, &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link changed origin", Retryable: true}
		}
		if next.Scheme != "https" && (next.Scheme != "http" || !c.cfg.AllowInsecureHTTP || (!isLoopbackHost(next.Hostname()) && next.Hostname() != "localhost")) {
			return "", nil, &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link uses an unapproved scheme", Retryable: true}
		}
		target = next
	} else {
		base, err := url.Parse(c.cfg.URL)
		if err != nil {
			return "", nil, httpConfigError("invalid source.url")
		}
		target = base
	}
	q := target.Query()
	switch c.cfg.Pagination.Mode {
	case "page":
		page := req.Page
		if page <= 0 {
			page = c.cfg.Pagination.StartPage
		}
		q.Set(c.cfg.Pagination.PageParam, strconv.Itoa(page))
	case "cursor":
		if req.Cursor != "" {
			q.Set(c.cfg.Pagination.CursorParam, req.Cursor)
		}
	}
	if c.cfg.Pagination.SizeParam != "" && c.cfg.Pagination.Mode != "none" {
		q.Set(c.cfg.Pagination.SizeParam, strconv.Itoa(c.cfg.Pagination.PageSize))
	}
	if c.cfg.Incremental.CursorPath != "" && req.IncrementalCursor != "" {
		q.Set(c.cfg.Incremental.CursorParam, req.IncrementalCursor)
	}
	target.RawQuery = q.Encode()
	return target.String(), target, nil
}

func (c *HTTPClient) applyAuth(req *http.Request) {
	for _, name := range sortedStringKeys(c.cfg.Headers) {
		req.Header.Set(name, c.cfg.Headers[name])
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "sandman-connector-http/1")
	}
	switch c.cfg.Auth.Type {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+c.creds.HTTPToken)
	case "basic":
		req.SetBasicAuth(c.cfg.Auth.Username, c.creds.HTTPPassword)
	case "header":
		req.Header.Set(c.cfg.Auth.Header, c.creds.HTTPToken)
	}
}

func (c *HTTPClient) validateNextURL(currentURL string, next string) (string, error) {
	next = strings.TrimSpace(next)
	if next == "" || len(next) > maxHTTPLinkLength || strings.ContainsAny(next, "\r\n\x00") {
		return "", &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link is invalid", Retryable: true}
	}
	base, err := url.Parse(currentURL)
	if err != nil {
		return "", &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination base URL is invalid", Retryable: true}
	}
	u, err := base.Parse(next)
	if err != nil || u.User != nil || u.Fragment != "" || isForbiddenHost(u.Hostname()) {
		return "", &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link is invalid or unsafe", Retryable: true}
	}
	if !strings.EqualFold(u.Scheme, base.Scheme) || !strings.EqualFold(u.Host, base.Host) {
		return "", &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link changed origin", Retryable: true}
	}
	resolved := u.String()
	if resolved == currentURL {
		return "", &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link did not advance", Retryable: true}
	}
	return resolved, nil
}

func (c *HTTPClient) nextFromLinkHeader(header, currentURL string) (string, error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return "", nil
	}
	for _, m := range httpLinkHeaderRE.FindAllStringSubmatch(header, -1) {
		params := strings.ToLower(m[2])
		if !strings.Contains(params, `rel="next"`) && !strings.Contains(params, "rel=next") {
			continue
		}
		ref := strings.TrimSpace(m[1])
		if ref == "" {
			return "", &HTTPError{Code: "source_inconsistent", Message: "HTTP pagination link is empty", Retryable: true}
		}
		return c.validateNextURL(currentURL, ref)
	}
	return "", nil
}

// FetchPage executes one page request with bounded retries, timeouts,
// conditional headers, rate-limit backoff, and a bounded response body.
func (c *HTTPClient) FetchPage(ctx context.Context, pageReq HTTPPageRequest, maxBody int64) (HTTPPageResponse, error) {
	requestURL, _, err := c.buildPageURL(pageReq)
	if err != nil {
		return HTTPPageResponse{}, err
	}
	if maxBody <= 0 || (c.cfg.MaxResponseBytes > 0 && maxBody > c.cfg.MaxResponseBytes) {
		maxBody = c.cfg.MaxResponseBytes
	}
	attempts := c.cfg.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr *HTTPError
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return HTTPPageResponse{}, lastErr
			}
			return HTTPPageResponse{}, c.classifyTransportError(ctx, nil, err)
		}
		reqCtx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
		req, err := http.NewRequestWithContext(reqCtx, c.cfg.Method, requestURL, nil)
		if err != nil {
			cancel()
			return HTTPPageResponse{}, httpConfigError(c.redact("cannot build HTTP source request"))
		}
		c.applyAuth(req)
		if pageReq.Conditional && c.cfg.Method == http.MethodGet {
			if pageReq.PriorETag != "" {
				req.Header.Set("If-None-Match", pageReq.PriorETag)
			}
			if pageReq.PriorLastModified != "" {
				req.Header.Set("If-Modified-Since", pageReq.PriorLastModified)
			}
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			cancel()
			he := c.classifyTransportError(ctx, reqCtx, err)
			lastErr = he
			if he.Retryable && attempt < attempts && ctx.Err() == nil {
				if sleepErr := c.sleep(ctx, c.backoff(attempt)); sleepErr != nil {
					return HTTPPageResponse{}, c.classifyTransportError(ctx, nil, sleepErr)
				}
				continue
			}
			return HTTPPageResponse{}, he
		}
		if resp.StatusCode == http.StatusNotModified && pageReq.Conditional {
			etag := sanitizeHTTPValidator(resp.Header.Get("ETag"))
			if etag == "" {
				etag = pageReq.PriorETag
			}
			lastMod := sanitizeHTTPValidator(resp.Header.Get("Last-Modified"))
			if lastMod == "" {
				lastMod = pageReq.PriorLastModified
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxHTTPErrorBodyBytes))
			_ = resp.Body.Close()
			cancel()
			return HTTPPageResponse{ETag: etag, LastModified: lastMod, RequestURL: requestURL, NotModified: true}, nil
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if resp.ContentLength >= 0 && resp.ContentLength > maxBody {
				_ = resp.Body.Close()
				cancel()
				return HTTPPageResponse{}, &HTTPError{Code: "bounds_exceeded", Message: fmt.Sprintf("HTTP source response exceeds %d bytes", maxBody), Retryable: false}
			}
			body, readErr := readBoundedBody(resp.Body, maxBody)
			_ = resp.Body.Close()
			if readErr != nil {
				cancel()
				if strings.Contains(readErr.Error(), "response exceeds") {
					return HTTPPageResponse{}, &HTTPError{Code: "bounds_exceeded", Message: fmt.Sprintf("HTTP source response exceeds %d bytes", maxBody), Retryable: false}
				}
				he := &HTTPError{Code: "source_unreachable", Message: c.redact("cannot read HTTP source response: " + readErr.Error()), Retryable: true}
				lastErr = he
				if attempt < attempts && ctx.Err() == nil {
					if sleepErr := c.sleep(ctx, c.backoff(attempt)); sleepErr != nil {
						return HTTPPageResponse{}, c.classifyTransportError(ctx, nil, sleepErr)
					}
					continue
				}
				return HTTPPageResponse{}, he
			}
			etag := sanitizeHTTPValidator(resp.Header.Get("ETag"))
			lastMod := sanitizeHTTPValidator(resp.Header.Get("Last-Modified"))
			cancel()
			return HTTPPageResponse{Body: body, ETag: etag, LastModified: lastMod, LinkHeader: resp.Header.Get("Link"), RequestURL: requestURL}, nil
		}
		retryAfter := parseHTTPRetryAfter(resp.Header.Get("Retry-After"), c.now())
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxHTTPErrorBodyBytes))
		_ = resp.Body.Close()
		cancel()
		he := classifyHTTPStatus(resp.StatusCode)
		he.Message = c.redact(he.Message)
		lastErr = he
		if he.Retryable && attempt < attempts && ctx.Err() == nil {
			delay := c.backoff(attempt)
			if retryAfter > delay {
				delay = retryAfter
			}
			if c.cfg.Retry.MaxBackoff > 0 && delay > c.cfg.Retry.MaxBackoff {
				delay = c.cfg.Retry.MaxBackoff
			}
			if sleepErr := c.sleep(ctx, delay); sleepErr != nil {
				return HTTPPageResponse{}, c.classifyTransportError(ctx, nil, sleepErr)
			}
			continue
		}
		return HTTPPageResponse{}, he
	}
	if lastErr != nil {
		return HTTPPageResponse{}, lastErr
	}
	return HTTPPageResponse{}, &HTTPError{Code: "source_unreachable", Message: "HTTP source request failed", Retryable: true}
}
