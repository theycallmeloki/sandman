package connectors

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	pathpkg "path"

	"sandman/client"
)

// S3-compatible source client (AWS S3 and MinIO) implementing the transport
// boundary described by ADR 0008 section 6/9: SigV4 signing, path-style or
// virtual-hosted addressing, ListObjectsV2/ListObjectVersions pagination with
// opaque continuation markers, versioning detection, streaming verified GETs,
// bounded retries/backoff, and uniform connector error classification.

const (
	s3ProviderName = "s3"
	s3ServiceName  = "s3"

	s3EmptyPayloadSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	defaultS3Region         = "us-east-1"
	defaultS3MaxObjectBytes = int64(256 << 20)

	// maxS3ResponseBytes bounds an XML control response (listing/versioning).
	maxS3ResponseBytes = int64(32 << 20)
	// maxS3ErrorBytes bounds the error document read for status classification.
	maxS3ErrorBytes = int64(64 << 10)
)

// S3RetryPolicy bounds transport retries within one client call.
type S3RetryPolicy struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// S3Config is the validated, non-secret source configuration for one S3
// connector. Credentials are supplied separately as resolved attempt
// credentials and are never stored on S3Config.
type S3Config struct {
	Endpoint          string
	Region            string
	Bucket            string
	Prefix            string
	Include           []string
	Exclude           []string
	PathStyle         bool
	Versioning        string // auto | required | disabled
	OnDelete          string // delete | retain
	MaxObjectBytes    int64
	AllowInsecureHTTP bool
	Retry             S3RetryPolicy
}

// S3ConfigFromConnector derives and validates an S3Config from a connector
// declaration, applying the schema defaults for omitted optional fields.
func S3ConfigFromConnector(decl client.Connector) (S3Config, error) {
	if decl.Source.Type != s3ProviderName {
		return S3Config{}, s3ConfigError(fmt.Sprintf("connector source type %q is not s3", decl.Source.Type))
	}
	src := decl.Source
	cfg := S3Config{
		Endpoint:          src.Endpoint,
		Region:            src.Region,
		Bucket:            src.Bucket,
		Prefix:            src.Prefix,
		Include:           append([]string(nil), src.Include...),
		Exclude:           append([]string(nil), src.Exclude...),
		PathStyle:         src.PathStyle,
		Versioning:        src.Versioning,
		OnDelete:          src.OnDelete,
		MaxObjectBytes:    src.MaxObjectBytes,
		AllowInsecureHTTP: src.AllowInsecureHTTP,
		Retry: S3RetryPolicy{
			MaxAttempts:    1,
			InitialBackoff: time.Second,
			MaxBackoff:     time.Minute,
		},
	}
	if cfg.Region == "" {
		cfg.Region = defaultS3Region
	}
	if cfg.Versioning == "" {
		cfg.Versioning = "auto"
	}
	if cfg.OnDelete == "" {
		cfg.OnDelete = "delete"
	}
	if cfg.MaxObjectBytes == 0 {
		cfg.MaxObjectBytes = defaultS3MaxObjectBytes
	}
	if decl.Policy != nil {
		if decl.Policy.Retry.MaxAttempts > 0 {
			cfg.Retry.MaxAttempts = decl.Policy.Retry.MaxAttempts
		}
		if decl.Policy.Retry.InitialBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.InitialBackoff)
			if err != nil || d <= 0 {
				return S3Config{}, s3ConfigError("policy.retry.initialBackoff must be a positive duration")
			}
			cfg.Retry.InitialBackoff = d
		}
		if decl.Policy.Retry.MaxBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.MaxBackoff)
			if err != nil || d <= 0 {
				return S3Config{}, s3ConfigError("policy.retry.maxBackoff must be a positive duration")
			}
			cfg.Retry.MaxBackoff = d
		}
	}
	if err := cfg.Validate(); err != nil {
		return S3Config{}, err
	}
	return cfg, nil
}

func s3ConfigError(message string) *S3Error {
	return &S3Error{Code: DiagInvalidConnector, Message: message, Retryable: false}
}

// Validate checks the endpoint, bucket/prefix, and option values. The
// declaration schema performs the same checks; this guards direct callers
// (tests and future adapter wiring) so unsafe endpoints never reach a request.
func (c S3Config) Validate() error {
	if c.Region == "" {
		c.Region = defaultS3Region
	}
	for _, r := range c.Region {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return s3ConfigError(fmt.Sprintf("invalid S3 region %q", c.Region))
		}
	}
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || u.Host == "" {
			return s3ConfigError(fmt.Sprintf("invalid S3 endpoint %q", c.Endpoint))
		}
		if u.User != nil {
			return &S3Error{Code: DiagSecretValue, Message: "S3 endpoint must not embed credentials in URL userinfo; use secret references", Retryable: false}
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return s3ConfigError("S3 endpoint must not include a query string or fragment")
		}
		host := u.Hostname()
		if isForbiddenHost(host) {
			return s3ConfigError(fmt.Sprintf("S3 endpoint host %q is a link-local/cloud metadata address and is refused", host))
		}
		switch u.Scheme {
		case "https":
		case "http":
			if !c.AllowInsecureHTTP {
				return s3ConfigError("plaintext http S3 endpoint requires allowInsecureHttp: true")
			}
			if !isLoopbackHost(host) && host != "localhost" {
				return s3ConfigError("allowInsecureHttp permits plaintext HTTP only for loopback endpoints")
			}
		default:
			return s3ConfigError("S3 endpoint must use https:// (or explicit loopback http with allowInsecureHttp: true)")
		}
	}
	if c.Bucket == "" {
		return s3ConfigError("source.bucket is required")
	}
	if len(c.Bucket) > maxPathLength || strings.ContainsAny(c.Bucket, `/\`) || c.Bucket == "." || c.Bucket == ".." {
		return s3ConfigError(fmt.Sprintf("invalid bucket name %q", c.Bucket))
	}
	if c.Prefix == "" {
		return s3ConfigError("source.prefix is required")
	}
	if err := validateRelativePrefix(c.Prefix, true); err != nil {
		return s3ConfigError(err.Error())
	}
	for _, p := range append(append([]string(nil), c.Include...), c.Exclude...) {
		if p == "" || len(p) > maxPatternLength || strings.ContainsAny(p, `/\`) || strings.Contains(p, "..") {
			return s3ConfigError(fmt.Sprintf("invalid path pattern %q", p))
		}
		if _, err := pathpkg.Match(p, "x"); err != nil {
			return s3ConfigError(fmt.Sprintf("invalid path glob %q: %v", p, err))
		}
	}
	switch c.Versioning {
	case "", "auto", "required", "disabled":
	default:
		return s3ConfigError(fmt.Sprintf("invalid versioning mode %q; allowed: auto, required, disabled", c.Versioning))
	}
	switch c.OnDelete {
	case "", "delete", "retain":
	default:
		return s3ConfigError(fmt.Sprintf("invalid onDelete policy %q; allowed: delete, retain", c.OnDelete))
	}
	if c.MaxObjectBytes < 0 || c.MaxObjectBytes > HardMaxBytes {
		return s3ConfigError(fmt.Sprintf("maxObjectBytes must be positive and at most %d", int64(HardMaxBytes)))
	}
	if c.Retry.MaxAttempts < 0 || c.Retry.MaxAttempts > 10 {
		return s3ConfigError(fmt.Sprintf("retry.maxAttempts must be between 1 and 10, got %d", c.Retry.MaxAttempts))
	}
	if c.Retry.InitialBackoff < 0 || c.Retry.MaxBackoff < 0 {
		return s3ConfigError("retry backoff durations must be positive")
	}
	if c.Retry.InitialBackoff > 0 && c.Retry.MaxBackoff > 0 && c.Retry.InitialBackoff > c.Retry.MaxBackoff {
		return s3ConfigError("retry.initialBackoff must be <= retry.maxBackoff")
	}
	return nil
}

// S3Error is a classified S3 client failure. Code matches the ADR 0008 error
// vocabulary; Message never contains credentials or response bodies.
type S3Error struct {
	Code         string
	Message      string
	Retryable    bool
	StatusCode   int
	ProviderCode string
}

func (e *S3Error) Error() string {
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
func (e *S3Error) AdapterError() *AdapterError {
	if e == nil {
		return nil
	}
	return &AdapterError{Code: e.Code, Message: e.Message, Retryable: e.Retryable}
}

// Unwrap exposes the shared AdapterError classification so an adapter may
// return a classified S3Error directly and the connector service still
// records its stable code and retryability.
func (e *S3Error) Unwrap() error { return e.AdapterError() }

// S3ClientOptions supplies testable time/transport dependencies. Zero values
// use the wall clock, real timers, and a secure default HTTP client.
type S3ClientOptions struct {
	HTTPClient *http.Client
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
}

var errS3RedirectRefused = errors.New("s3 redirect to a different origin refused")

// S3Client is an authenticated S3-compatible HTTP client bound to one
// connector configuration and one attempt's resolved credentials. It is safe
// for concurrent use.
type S3Client struct {
	cfg        S3Config
	creds      Credentials
	httpClient *http.Client
	scheme     string
	endpoint   string // endpoint host[:port], used for path-style and as suffix for virtual-hosted requests
	basePath   string
	now        func() time.Time
	sleep      func(ctx context.Context, d time.Duration) error
}

// NewS3Client validates config/credentials and builds a client. Missing
// credentials fail closed with credentials_unavailable before any request.
func NewS3Client(cfg S3Config, creds Credentials, opts S3ClientOptions) (*S3Client, error) {
	if cfg.Region == "" {
		cfg.Region = defaultS3Region
	}
	if cfg.Versioning == "" {
		cfg.Versioning = "auto"
	}
	if cfg.OnDelete == "" {
		cfg.OnDelete = "delete"
	}
	if cfg.MaxObjectBytes == 0 {
		cfg.MaxObjectBytes = defaultS3MaxObjectBytes
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if creds.S3AccessKeyID == "" || creds.S3SecretAccessKey == "" {
		return nil, &S3Error{Code: "credentials_unavailable", Message: "S3 access key id and secret access key are required", Retryable: false}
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

	c := &S3Client{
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

	if cfg.Endpoint == "" {
		c.scheme = "https"
		c.endpoint = "s3." + cfg.Region + ".amazonaws.com"
	} else {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil {
			return nil, s3ConfigError(fmt.Sprintf("invalid S3 endpoint %q", cfg.Endpoint))
		}
		c.scheme = u.Scheme
		c.endpoint = u.Host
		c.basePath = strings.TrimRight(u.Path, "/")
	}
	if !cfg.PathStyle {
		host := c.endpoint
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if isLoopbackHost(host) || host == "localhost" || net.ParseIP(strings.Trim(host, "[]")) != nil {
			return nil, s3ConfigError("S3 endpoint with an IP or localhost host requires pathStyle: true")
		}
	}
	c.httpClient = s3HTTPClient(opts.HTTPClient)
	return c, nil
}

// NewS3ClientFromConnector builds a client from a validated connector
// declaration using credentials resolved for one attempt.
func NewS3ClientFromConnector(decl client.Connector, creds Credentials, opts S3ClientOptions) (*S3Client, error) {
	cfg, err := S3ConfigFromConnector(decl)
	if err != nil {
		return nil, err
	}
	return NewS3Client(cfg, creds, opts)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func s3HTTPClient(original *http.Client) *http.Client {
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
		if len(via) >= 5 {
			return errS3RedirectRefused
		}
		if len(via) == 0 {
			return nil
		}
		first := via[0].URL
		if !strings.EqualFold(first.Scheme, req.URL.Scheme) || !strings.EqualFold(first.Host, req.URL.Host) {
			return errS3RedirectRefused
		}
		return nil
	}
	return &c
}

// Config returns the client's validated source configuration.
func (c *S3Client) Config() S3Config { return c.cfg }

func (c *S3Client) redact(message string) string {
	return c.creds.Redact(message)
}

func (c *S3Client) requestHost() string {
	if c.cfg.PathStyle {
		return c.endpoint
	}
	return c.cfg.Bucket + "." + c.endpoint
}

func (c *S3Client) bucketRawPath() string {
	base := c.basePath
	if c.cfg.PathStyle {
		return base + "/" + c.cfg.Bucket
	}
	return base
}

func (c *S3Client) rawPathForObject(key string) string {
	base := c.bucketRawPath()
	raw := base
	if key != "" {
		raw = base + "/" + key
	}
	if raw == "" {
		raw = "/"
	}
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	return raw
}

// escapeS3Path percent-encodes every path segment using the SigV4 unreserved
// set while preserving the segment separators.
func escapeS3Path(p string) string {
	if p == "" {
		return "/"
	}
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = awsURIEncode(part, true)
	}
	return strings.Join(parts, "/")
}

func awsURIEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := range len(s) {
		ch := s[i]
		switch {
		case (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') ||
			ch == '-' || ch == '_' || ch == '.' || ch == '~':
			b.WriteByte(ch)
		case ch == '/' && !encodeSlash:
			b.WriteByte('/')
		default:
			b.WriteByte('%')
			const upperHex = "0123456789ABCDEF"
			b.WriteByte(upperHex[ch>>4])
			b.WriteByte(upperHex[ch&0x0f])
		}
	}
	return b.String()
}

type s3QueryPair struct {
	Key   string
	Value string
}

func s3CanonicalQuery(pairs []s3QueryPair) string {
	if len(pairs) == 0 {
		return ""
	}
	encoded := make([]string, 0, len(pairs))
	for _, p := range pairs {
		encoded = append(encoded, awsURIEncode(p.Key, true)+"="+awsURIEncode(p.Value, true))
	}
	sort.Strings(encoded)
	return strings.Join(encoded, "&")
}

// s3SignV4 computes the SigV4 Authorization header for a request. headers
// carries additional headers that participate in the signature (for example
// Range); host, x-amz-content-sha256, x-amz-date, and any session token are
// always signed.
func s3SignV4(now time.Time, region, accessKey, secretKey, sessionToken, method, canonicalURI, canonicalQuery, host, payloadHash string, headers map[string]string) string {
	t := now.UTC()
	amzDate := t.Format("20060102T150405Z")
	dateStamp := t.Format("20060102")
	if payloadHash == "" {
		payloadHash = s3EmptyPayloadSHA256
	}

	all := map[string]string{}
	for k, v := range headers {
		all[strings.ToLower(k)] = v
	}
	all["host"] = host
	all["x-amz-content-sha256"] = payloadHash
	all["x-amz-date"] = amzDate
	if sessionToken != "" {
		all["x-amz-security-token"] = sessionToken
	}
	names := make([]string, 0, len(all))
	for k := range all {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonicalHeaders strings.Builder
	for _, k := range names {
		val := strings.Join(strings.Fields(all[k]), " ")
		canonicalHeaders.WriteString(k)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(val)
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(names, ";")

	canonicalRequest := method + "\n" +
		canonicalURI + "\n" +
		canonicalQuery + "\n" +
		canonicalHeaders.String() + "\n" +
		signedHeaders + "\n" +
		payloadHash

	reqHash := sha256.Sum256([]byte(canonicalRequest))
	scope := dateStamp + "/" + region + "/" + s3ServiceName + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(reqHash[:])

	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, s3ServiceName)
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	return "AWS4-HMAC-SHA256 Credential=" + accessKey + "/" + scope +
		", SignedHeaders=" + signedHeaders + ", Signature=" + signature
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func (c *S3Client) backoff(attempt int) time.Duration {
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

func (c *S3Client) classifyTransportError(err error) *S3Error {
	if errors.Is(err, errS3RedirectRefused) {
		return &S3Error{Code: "source_unreachable", Message: "S3 redirect to a different origin was refused", Retryable: false}
	}
	if errors.Is(err, context.Canceled) {
		return &S3Error{Code: "cancelled", Message: "S3 request cancelled", Retryable: false}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &S3Error{Code: "source_timeout", Message: "S3 request timed out", Retryable: true}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &S3Error{Code: "source_timeout", Message: "S3 request timed out", Retryable: true}
	}
	msg := c.redact("S3 request failed: " + err.Error())
	return &S3Error{Code: "source_unreachable", Message: msg, Retryable: true}
}

func sanitizeS3ProviderCode(code string) string {
	code = strings.TrimSpace(code)
	if len(code) > 64 {
		code = code[:64]
	}
	for _, r := range code {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return ""
	}
	return code
}

func classifyS3Status(status int, providerCode string) *S3Error {
	providerCode = sanitizeS3ProviderCode(providerCode)
	base := fmt.Sprintf("S3 request failed (status %d", status)
	if providerCode != "" {
		base += ", code " + providerCode
	}
	base += ")"
	mk := func(code, msg string, retry bool) *S3Error {
		return &S3Error{Code: code, Message: msg, Retryable: retry, StatusCode: status, ProviderCode: providerCode}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return mk("auth_failed", base, false)
	case status == http.StatusTooManyRequests:
		return mk("rate_limited", base, true)
	case status == http.StatusRequestTimeout:
		return mk("source_timeout", base, true)
	case status == http.StatusNotFound:
		switch providerCode {
		case "NoSuchBucket":
			return mk(DiagInvalidConnector, "S3 bucket does not exist: "+base, false)
		case "NoSuchKey", "NoSuchVersion":
			return mk("source_changed", "S3 object changed or disappeared: "+base, true)
		default:
			return mk(DiagInvalidConnector, base, false)
		}
	case status == http.StatusMovedPermanently || status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect:
		return mk(DiagInvalidConnector, "S3 endpoint redirected; verify the configured endpoint and region: "+base, false)
	case status == http.StatusConflict:
		return mk("source_inconsistent", base, true)
	case status >= 500:
		if providerCode == "SlowDown" || providerCode == "RequestTimeout" {
			return mk("rate_limited", base, true)
		}
		return mk("source_unreachable", base, true)
	case status >= 400:
		switch providerCode {
		case "InvalidAccessKeyId", "SignatureDoesNotMatch", "ExpiredToken", "InvalidToken", "TokenRefreshRequired", "AuthorizationHeaderMalformed", "RequestTimeTooSkewed":
			return mk("auth_failed", base, false)
		case "SlowDown", "Throttling", "ThrottlingException", "RequestLimitExceeded":
			return mk("rate_limited", base, true)
		}
		return mk(DiagInvalidConnector, base, false)
	default:
		return mk("source_unreachable", base, true)
	}
}

type s3ErrorDocument struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
}

func readS3ErrorCode(resp *http.Response) string {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxS3ErrorBytes+1))
	if err != nil || len(body) == 0 || int64(len(body)) > maxS3ErrorBytes {
		return ""
	}
	var doc s3ErrorDocument
	if err := xml.Unmarshal(body, &doc); err != nil {
		return ""
	}
	return doc.Code
}

// doRequest executes a signed GET/HEAD request with bounded retries. validate,
// when non-nil, runs on a successful HTTP status before the body is returned;
// a retryable validation failure closes the body and is retried.
func (c *S3Client) doRequest(ctx context.Context, method, rawPath string, pairs []s3QueryPair, validate func(*http.Response) error) (*http.Response, error) {
	canonicalURI := escapeS3Path(rawPath)
	canonicalQuery := s3CanonicalQuery(pairs)
	host := c.requestHost()
	maxAttempts := c.cfg.Retry.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr *S3Error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, c.classifyTransportError(err)
		}
		now := c.now()
		amzDate := now.UTC().Format("20060102T150405Z")
		auth := s3SignV4(now, c.cfg.Region, c.creds.S3AccessKeyID, c.creds.S3SecretAccessKey, c.creds.S3SessionToken,
			method, canonicalURI, canonicalQuery, host, s3EmptyPayloadSHA256, nil)
		u := &url.URL{
			Scheme:   c.scheme,
			Host:     host,
			Path:     rawPath,
			RawPath:  canonicalURI,
			RawQuery: canonicalQuery,
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, &S3Error{Code: DiagInvalidConnector, Message: c.redact("cannot build S3 request: " + err.Error()), Retryable: false}
		}
		// Preserve the exact escaped path/query used in the canonical request.
		req.URL = u
		req.Host = host
		req.Header.Set("x-amz-date", amzDate)
		req.Header.Set("x-amz-content-sha256", s3EmptyPayloadSHA256)
		if c.creds.S3SessionToken != "" {
			req.Header.Set("x-amz-security-token", c.creds.S3SessionToken)
		}
		req.Header.Set("Authorization", auth)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			se := c.classifyTransportError(err)
			lastErr = se
			if se.Retryable && attempt < maxAttempts && ctx.Err() == nil {
				if sleepErr := c.sleep(ctx, c.backoff(attempt)); sleepErr != nil {
					return nil, c.classifyTransportError(sleepErr)
				}
				continue
			}
			return nil, se
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if validate != nil {
				if verr := validate(resp); verr != nil {
					_ = resp.Body.Close()
					var se *S3Error
					if errors.As(verr, &se) {
						se.Message = c.redact(se.Message)
						lastErr = se
						if se.Retryable && attempt < maxAttempts && ctx.Err() == nil {
							if sleepErr := c.sleep(ctx, c.backoff(attempt)); sleepErr != nil {
								return nil, c.classifyTransportError(sleepErr)
							}
							continue
						}
						return nil, se
					}
					return nil, verr
				}
			}
			return resp, nil
		}
		providerCode := readS3ErrorCode(resp)
		_ = resp.Body.Close()
		se := classifyS3Status(resp.StatusCode, providerCode)
		se.Message = c.redact(se.Message)
		lastErr = se
		if se.Retryable && attempt < maxAttempts && ctx.Err() == nil {
			if sleepErr := c.sleep(ctx, c.backoff(attempt)); sleepErr != nil {
				return nil, c.classifyTransportError(sleepErr)
			}
			continue
		}
		return nil, se
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, &S3Error{Code: "source_unreachable", Message: "S3 request failed", Retryable: true}
}

// S3VersioningState is the effective bucket versioning state detected for a
// scan.
type S3VersioningState string

const (
	S3VersioningEnabled   S3VersioningState = "enabled"
	S3VersioningSuspended S3VersioningState = "suspended"
	S3VersioningDisabled  S3VersioningState = "disabled"
)

// S3ListingMode identifies the listing API used for a scan.
type S3ListingMode string

const (
	S3ListModeObjects  S3ListingMode = "objects"  // ListObjectsV2
	S3ListModeVersions S3ListingMode = "versions" // ListObjectVersions
)

type s3VersioningConfiguration struct {
	XMLName xml.Name `xml:"VersioningConfiguration"`
	Status  string   `xml:"Status"`
}

// DetectVersioning resolves the effective versioning state and listing mode
// according to the configured versioning policy:
//   - disabled: no request; unversioned listing.
//   - required: bucket must be Enabled or the run fails closed.
//   - auto: Enabled buckets list versions (immutable VersionId pinning);
//     disabled or suspended buckets use ListObjectsV2 with ETag+size as
//     change detectors only (a suspended "null" VersionId is not immutable).
func (c *S3Client) DetectVersioning(ctx context.Context) (S3VersioningState, S3ListingMode, error) {
	switch c.cfg.Versioning {
	case "disabled":
		return S3VersioningDisabled, S3ListModeObjects, nil
	case "required", "auto":
	default:
		return "", "", s3ConfigError(fmt.Sprintf("invalid versioning mode %q", c.cfg.Versioning))
	}
	resp, err := c.doRequest(ctx, http.MethodGet, c.rawPathForObject(""), []s3QueryPair{{Key: "versioning", Value: ""}}, nil)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	body, err := readBoundedBody(resp.Body, maxS3ResponseBytes)
	if err != nil {
		return "", "", &S3Error{Code: "source_inconsistent", Message: c.redact("cannot read S3 versioning response: " + err.Error()), Retryable: true}
	}
	var cfg s3VersioningConfiguration
	if err := xml.Unmarshal(body, &cfg); err != nil {
		return "", "", &S3Error{Code: "source_inconsistent", Message: "invalid S3 versioning response", Retryable: true}
	}
	var state S3VersioningState
	switch strings.TrimSpace(cfg.Status) {
	case "Enabled":
		state = S3VersioningEnabled
	case "Suspended":
		state = S3VersioningSuspended
	case "":
		state = S3VersioningDisabled
	default:
		return "", "", &S3Error{Code: "source_inconsistent", Message: "unrecognized S3 versioning status", Retryable: false}
	}
	if c.cfg.Versioning == "required" && state != S3VersioningEnabled {
		return "", "", &S3Error{Code: DiagInvalidConnector, Message: "S3 bucket versioning is required but not enabled", Retryable: false}
	}
	if state == S3VersioningEnabled {
		return state, S3ListModeVersions, nil
	}
	return state, S3ListModeObjects, nil
}

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		return io.ReadAll(r)
	}
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return body, nil
}

// S3ListRequest is one page request for either listing API. For unversioned
// listing use ContinuationToken; for versioned listing use KeyMarker and
// VersionIDMarker.
type S3ListRequest struct {
	Prefix            string
	MaxKeys           int
	ContinuationToken string
	KeyMarker         string
	VersionIDMarker   string
}

// S3ListEntry is one object or version entry returned by a listing page.
type S3ListEntry struct {
	Key          string
	VersionID    string
	ETag         string
	Size         int64
	LastModified time.Time
	IsLatest     bool
	DeleteMarker bool
}

// S3ListPage is one normalized listing page. Exactly one of
// NextContinuationToken or the version markers is populated when IsTruncated.
type S3ListPage struct {
	Entries               []S3ListEntry
	IsTruncated           bool
	NextContinuationToken string
	NextKeyMarker         string
	NextVersionIDMarker   string
}

type xmlListObjectsV2 struct {
	XMLName               xml.Name              `xml:"ListBucketResult"`
	IsTruncated           bool                  `xml:"IsTruncated"`
	NextContinuationToken string                `xml:"NextContinuationToken"`
	Contents              []xmlS3ObjectContents `xml:"Contents"`
}

type xmlS3ObjectContents struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
}

// ListObjectsV2 fetches one bounded, unversioned listing page.
func (c *S3Client) ListObjectsV2(ctx context.Context, req S3ListRequest) (S3ListPage, error) {
	pairs := []s3QueryPair{{Key: "list-type", Value: "2"}}
	if req.Prefix != "" {
		pairs = append(pairs, s3QueryPair{Key: "prefix", Value: req.Prefix})
	}
	if req.MaxKeys > 0 {
		pairs = append(pairs, s3QueryPair{Key: "max-keys", Value: fmt.Sprintf("%d", req.MaxKeys)})
	}
	if req.ContinuationToken != "" {
		pairs = append(pairs, s3QueryPair{Key: "continuation-token", Value: req.ContinuationToken})
	}
	resp, err := c.doRequest(ctx, http.MethodGet, c.rawPathForObject(""), pairs, nil)
	if err != nil {
		return S3ListPage{}, err
	}
	defer resp.Body.Close()
	body, err := readBoundedBody(resp.Body, maxS3ResponseBytes)
	if err != nil {
		return S3ListPage{}, &S3Error{Code: "source_inconsistent", Message: c.redact("cannot read S3 listing response: " + err.Error()), Retryable: true}
	}
	var doc xmlListObjectsV2
	if err := xml.Unmarshal(body, &doc); err != nil {
		return S3ListPage{}, &S3Error{Code: "source_inconsistent", Message: "invalid S3 ListObjectsV2 response", Retryable: true}
	}
	page := S3ListPage{
		Entries:               make([]S3ListEntry, 0, len(doc.Contents)),
		IsTruncated:           doc.IsTruncated,
		NextContinuationToken: doc.NextContinuationToken,
	}
	for _, obj := range doc.Contents {
		entry := S3ListEntry{
			Key:      obj.Key,
			ETag:     obj.ETag,
			Size:     obj.Size,
			IsLatest: true,
		}
		if obj.LastModified != "" {
			if ts, err := time.Parse(time.RFC3339, obj.LastModified); err == nil {
				entry.LastModified = ts.UTC()
			}
		}
		page.Entries = append(page.Entries, entry)
	}
	if page.IsTruncated && page.NextContinuationToken == "" {
		return S3ListPage{}, &S3Error{Code: "source_inconsistent", Message: "S3 returned a truncated listing without a continuation token", Retryable: true}
	}
	if page.IsTruncated && req.ContinuationToken != "" && page.NextContinuationToken == req.ContinuationToken {
		return S3ListPage{}, &S3Error{Code: "source_inconsistent", Message: "S3 listing pagination cursor did not advance", Retryable: true}
	}
	return page, nil
}

type xmlS3VersionEntry struct {
	Key          string `xml:"Key"`
	VersionID    string `xml:"VersionId"`
	IsLatest     bool   `xml:"IsLatest"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
}

type xmlS3DeleteMarker struct {
	Key          string `xml:"Key"`
	VersionID    string `xml:"VersionId"`
	IsLatest     bool   `xml:"IsLatest"`
	LastModified string `xml:"LastModified"`
}

// ListObjectVersions fetches one bounded versioned listing page, including
// non-latest versions and delete markers so the caller can derive the live
// object set.
func (c *S3Client) ListObjectVersions(ctx context.Context, req S3ListRequest) (S3ListPage, error) {
	pairs := []s3QueryPair{{Key: "versions", Value: ""}}
	if req.Prefix != "" {
		pairs = append(pairs, s3QueryPair{Key: "prefix", Value: req.Prefix})
	}
	if req.MaxKeys > 0 {
		pairs = append(pairs, s3QueryPair{Key: "max-keys", Value: fmt.Sprintf("%d", req.MaxKeys)})
	}
	if req.KeyMarker != "" {
		pairs = append(pairs, s3QueryPair{Key: "key-marker", Value: req.KeyMarker})
	}
	if req.VersionIDMarker != "" {
		pairs = append(pairs, s3QueryPair{Key: "version-id-marker", Value: req.VersionIDMarker})
	}
	resp, err := c.doRequest(ctx, http.MethodGet, c.rawPathForObject(""), pairs, nil)
	if err != nil {
		return S3ListPage{}, err
	}
	defer resp.Body.Close()
	body, err := readBoundedBody(resp.Body, maxS3ResponseBytes)
	if err != nil {
		return S3ListPage{}, &S3Error{Code: "source_inconsistent", Message: c.redact("cannot read S3 version listing response: " + err.Error()), Retryable: true}
	}
	page, err := parseS3VersionsPage(body)
	if err != nil {
		return S3ListPage{}, &S3Error{Code: "source_inconsistent", Message: err.Error(), Retryable: true}
	}
	if page.IsTruncated && page.NextKeyMarker == "" && page.NextVersionIDMarker == "" {
		return S3ListPage{}, &S3Error{Code: "source_inconsistent", Message: "S3 returned a truncated version listing without a continuation marker", Retryable: true}
	}
	if page.IsTruncated && req.KeyMarker != "" && page.NextKeyMarker == req.KeyMarker && page.NextVersionIDMarker == req.VersionIDMarker {
		return S3ListPage{}, &S3Error{Code: "source_inconsistent", Message: "S3 version listing pagination cursor did not advance", Retryable: true}
	}
	return page, nil
}

func parseS3VersionsPage(body []byte) (S3ListPage, error) {
	dec := xml.NewDecoder(strings.NewReader(string(body)))
	var page S3ListPage
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return S3ListPage{}, errors.New("invalid S3 ListObjectVersions response")
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "IsTruncated":
			var v bool
			if err := dec.DecodeElement(&v, &se); err != nil {
				return S3ListPage{}, errors.New("invalid S3 ListObjectVersions truncation flag")
			}
			page.IsTruncated = v
		case "NextKeyMarker":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return S3ListPage{}, errors.New("invalid S3 ListObjectVersions key marker")
			}
			page.NextKeyMarker = v
		case "NextVersionIdMarker":
			var v string
			if err := dec.DecodeElement(&v, &se); err != nil {
				return S3ListPage{}, errors.New("invalid S3 ListObjectVersions version marker")
			}
			page.NextVersionIDMarker = v
		case "Version":
			var v xmlS3VersionEntry
			if err := dec.DecodeElement(&v, &se); err != nil {
				return S3ListPage{}, errors.New("invalid S3 ListObjectVersions version entry")
			}
			entry := S3ListEntry{
				Key:          v.Key,
				VersionID:    v.VersionID,
				ETag:         v.ETag,
				Size:         v.Size,
				IsLatest:     v.IsLatest,
				DeleteMarker: false,
			}
			if v.LastModified != "" {
				if ts, err := time.Parse(time.RFC3339, v.LastModified); err == nil {
					entry.LastModified = ts.UTC()
				}
			}
			page.Entries = append(page.Entries, entry)
		case "DeleteMarker":
			var v xmlS3DeleteMarker
			if err := dec.DecodeElement(&v, &se); err != nil {
				return S3ListPage{}, errors.New("invalid S3 ListObjectVersions delete marker")
			}
			entry := S3ListEntry{
				Key:          v.Key,
				VersionID:    v.VersionID,
				IsLatest:     v.IsLatest,
				DeleteMarker: true,
			}
			if v.LastModified != "" {
				if ts, err := time.Parse(time.RFC3339, v.LastModified); err == nil {
					entry.LastModified = ts.UTC()
				}
			}
			page.Entries = append(page.Entries, entry)
		}
	}
	return page, nil
}

// S3ObjectRef identifies one object identity to fetch. VersionID pins
// immutable bytes when bucket versioning is enabled; ETag and Size are
// verification/change detectors (never trusted as content digests).
type S3ObjectRef struct {
	Key       string
	VersionID string
	ETag      string
	Size      int64
}

// S3Downloaded is the verified result of a streamed GET.
type S3Downloaded struct {
	Key       string
	VersionID string
	ETag      string
	Size      int64
	SHA256    string
}

// normalizeETag trims surrounding whitespace and optional quotes so listing
// and response header forms compare equal.
func normalizeETag(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "W/")
	s = strings.Trim(s, `"`)
	return s
}

// S3ObjectReader streams object bytes while computing SHA-256 and enforcing
// planned size/ETag/VersionId expectations. Any mismatch surfaces on Read as
// a classified source_changed error so staging never commits unverified
// bytes.
type S3ObjectReader struct {
	body      io.ReadCloser
	ref       S3ObjectRef
	maxBytes  int64
	hasher    hash.Hash
	n         int64
	versionID string
	etag      string
	verify    func() error
	finished  bool
	finalErr  error
	closed    bool
}

func (r *S3ObjectReader) Read(p []byte) (int, error) {
	if r.finalErr != nil {
		return 0, r.finalErr
	}
	if r.finished {
		return 0, io.EOF
	}
	n, err := r.body.Read(p)
	if n > 0 {
		r.n += int64(n)
		if r.maxBytes > 0 && r.n > r.maxBytes {
			r.finalErr = &S3Error{Code: "bounds_exceeded", Message: fmt.Sprintf("S3 object %q exceeds maxObjectBytes (%d)", boundedKey(r.ref.Key), r.maxBytes), Retryable: false}
			return 0, r.finalErr
		}
		_, _ = r.hasher.Write(p[:n])
	}
	if err == io.EOF {
		r.finished = true
		if verr := r.verify(); verr != nil {
			r.finalErr = verr
			return n, r.finalErr
		}
		return n, io.EOF
	}
	if err != nil {
		if r.finalErr == nil {
			r.finalErr = &S3Error{Code: "source_unreachable", Message: "S3 object stream failed: " + err.Error(), Retryable: true}
		}
		return n, r.finalErr
	}
	return n, nil
}

func (r *S3ObjectReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	return r.body.Close()
}

// SHA256 returns the lowercase hex digest of bytes read so far. It is only a
// complete verified digest after Read returns io.EOF with no error.
func (r *S3ObjectReader) SHA256() string {
	return hex.EncodeToString(r.hasher.Sum(nil))
}

// Downloaded returns metadata for a fully read object.
func (r *S3ObjectReader) Downloaded() S3Downloaded {
	return S3Downloaded{
		Key:       r.ref.Key,
		VersionID: r.versionID,
		ETag:      r.etag,
		Size:      r.n,
		SHA256:    r.SHA256(),
	}
}

func boundedKey(key string) string {
	if len(key) > 128 {
		return key[:128] + "..."
	}
	return key
}

// OpenObject opens a streaming GET for ref, validating response headers
// (VersionId, ETag, Content-Length, maxObjectBytes) before any bytes are
// returned to the caller. Retryable header mismatches are retried boundedly.
func (c *S3Client) OpenObject(ctx context.Context, ref S3ObjectRef) (*S3ObjectReader, error) {
	if ref.Key == "" {
		return nil, s3ConfigError("S3 object key is required")
	}
	if c.cfg.MaxObjectBytes > 0 && ref.Size > c.cfg.MaxObjectBytes {
		return nil, &S3Error{Code: "bounds_exceeded", Message: fmt.Sprintf("S3 object %q size %d exceeds maxObjectBytes (%d)", boundedKey(ref.Key), ref.Size, c.cfg.MaxObjectBytes), Retryable: false}
	}
	pairs := []s3QueryPair{}
	if ref.VersionID != "" {
		pairs = append(pairs, s3QueryPair{Key: "versionId", Value: ref.VersionID})
	}
	validate := func(resp *http.Response) error {
		gotVersion := resp.Header.Get("x-amz-version-id")
		if ref.VersionID != "" && gotVersion != "" && gotVersion != ref.VersionID {
			return &S3Error{Code: "source_changed", Message: fmt.Sprintf("S3 object %q VersionId mismatch", boundedKey(ref.Key)), Retryable: true}
		}
		if resp.ContentLength >= 0 && ref.Size >= 0 && resp.ContentLength != ref.Size {
			return &S3Error{Code: "source_changed", Message: fmt.Sprintf("S3 object %q size changed (planned %d, response %d)", boundedKey(ref.Key), ref.Size, resp.ContentLength), Retryable: true}
		}
		if c.cfg.MaxObjectBytes > 0 && resp.ContentLength > c.cfg.MaxObjectBytes {
			return &S3Error{Code: "bounds_exceeded", Message: fmt.Sprintf("S3 object %q exceeds maxObjectBytes (%d)", boundedKey(ref.Key), c.cfg.MaxObjectBytes), Retryable: false}
		}
		gotETag := resp.Header.Get("ETag")
		if ref.ETag != "" && gotETag != "" && normalizeETag(ref.ETag) != normalizeETag(gotETag) {
			return &S3Error{Code: "source_changed", Message: fmt.Sprintf("S3 object %q ETag changed", boundedKey(ref.Key)), Retryable: true}
		}
		return nil
	}
	resp, err := c.doRequest(ctx, http.MethodGet, c.rawPathForObject(ref.Key), pairs, validate)
	if err != nil {
		return nil, err
	}
	versionID := resp.Header.Get("x-amz-version-id")
	if versionID == "" {
		versionID = ref.VersionID
	}
	etag := normalizeETag(resp.Header.Get("ETag"))
	if etag == "" {
		etag = normalizeETag(ref.ETag)
	}
	reader := &S3ObjectReader{
		body:      resp.Body,
		ref:       ref,
		maxBytes:  c.cfg.MaxObjectBytes,
		hasher:    sha256.New(),
		versionID: versionID,
		etag:      etag,
	}
	reader.verify = func() error {
		if ref.Size >= 0 && reader.n != ref.Size {
			return &S3Error{Code: "source_changed", Message: fmt.Sprintf("S3 object %q size changed while reading (planned %d, read %d)", boundedKey(ref.Key), ref.Size, reader.n), Retryable: true}
		}
		if c.cfg.MaxObjectBytes > 0 && reader.n > c.cfg.MaxObjectBytes {
			return &S3Error{Code: "bounds_exceeded", Message: fmt.Sprintf("S3 object %q exceeds maxObjectBytes (%d)", boundedKey(ref.Key), c.cfg.MaxObjectBytes), Retryable: false}
		}
		return nil
	}
	return reader, nil
}

// StreamObject streams one object to dst (without whole-object buffering),
// verifying planned identity/size and returning the computed SHA-256.
func (c *S3Client) StreamObject(ctx context.Context, ref S3ObjectRef, dst io.Writer) (S3Downloaded, error) {
	reader, err := c.OpenObject(ctx, ref)
	if err != nil {
		return S3Downloaded{}, err
	}
	defer func() { _ = reader.Close() }()
	if _, err := io.Copy(dst, reader); err != nil {
		if s3err, ok := err.(*S3Error); ok {
			s3err.Message = c.redact(s3err.Message)
			return S3Downloaded{}, s3err
		}
		return S3Downloaded{}, &S3Error{Code: "source_changed", Message: c.redact("S3 object stream failed: " + err.Error()), Retryable: true}
	}
	meta := reader.Downloaded()
	if meta.Size != reader.n || reader.finalErr != nil {
		if reader.finalErr != nil {
			return S3Downloaded{}, reader.finalErr
		}
		return S3Downloaded{}, &S3Error{Code: "source_changed", Message: fmt.Sprintf("S3 object %q did not verify", boundedKey(ref.Key)), Retryable: true}
	}
	return meta, nil
}
