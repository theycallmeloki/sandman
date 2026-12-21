package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	pathpkg "path"

	"sandman/client"
)

// Hugging Face Hub source client for datasets and models. It speaks the Hub
// HTTP subset used by the connector: revision resolution to an immutable
// commit SHA, recursive tree listing with optional cursor links, and
// revision-pinned file resolution. Tokens are optional secret references,
// sent only as a Bearer authorization header and never logged or embedded in
// URLs. Cross-origin redirects (for example Hub LFS/CDN redirects) are
// followed only for file resolve GETs and never carry the authorization
// header.

const (
	huggingFaceProviderName = "huggingface"
	huggingFaceDefaultHost  = "huggingface.co"

	defaultHuggingFaceMaxObjectBytes = int64(256 << 20)

	// maxHuggingFaceResponseBytes bounds a metadata/tree JSON response.
	maxHuggingFaceResponseBytes = int64(64 << 20)
	// maxHuggingFaceErrorBytes bounds the discarded error body read.
	maxHuggingFaceErrorBytes = int64(64 << 10)
	maxHuggingFaceNextURILen = 4096
)

// HuggingFaceRetryPolicy bounds transport retries within one client call.
type HuggingFaceRetryPolicy struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// HuggingFaceConfig is the validated, non-secret source configuration for one
// Hugging Face connector. Credentials (an optional API token) are supplied
// separately as resolved attempt credentials and are never stored here.
type HuggingFaceConfig struct {
	Endpoint          string
	RepoType          string // dataset | model
	RepoID            string
	Revision          string // requested branch, tag, or commit SHA (default main)
	Prefix            string // optional repository subdirectory
	Include           []string
	Exclude           []string
	MaxObjectBytes    int64
	AllowInsecureHTTP bool
	Retry             HuggingFaceRetryPolicy
}

// HuggingFaceConfigFromConnector derives and validates a HuggingFaceConfig
// from a connector declaration, applying documented schema defaults.
func HuggingFaceConfigFromConnector(decl client.Connector) (HuggingFaceConfig, error) {
	if decl.Source.Type != huggingFaceProviderName {
		return HuggingFaceConfig{}, huggingFaceConfigError(fmt.Sprintf("connector source type %q is not huggingface", decl.Source.Type))
	}
	src := decl.Source
	cfg := HuggingFaceConfig{
		Endpoint:          src.Endpoint,
		RepoType:          src.RepoType,
		RepoID:            src.RepoID,
		Revision:          src.Revision,
		Prefix:            strings.TrimSuffix(src.Prefix, "/"),
		Include:           append([]string(nil), src.Include...),
		Exclude:           append([]string(nil), src.Exclude...),
		MaxObjectBytes:    src.MaxObjectBytes,
		AllowInsecureHTTP: src.AllowInsecureHTTP,
		Retry: HuggingFaceRetryPolicy{
			MaxAttempts:    1,
			InitialBackoff: time.Second,
			MaxBackoff:     time.Minute,
		},
	}
	if cfg.Revision == "" {
		cfg.Revision = "main"
	}
	if cfg.MaxObjectBytes == 0 {
		cfg.MaxObjectBytes = defaultHuggingFaceMaxObjectBytes
	}
	if decl.Policy != nil {
		if decl.Policy.Retry.MaxAttempts > 0 {
			cfg.Retry.MaxAttempts = decl.Policy.Retry.MaxAttempts
		}
		if decl.Policy.Retry.InitialBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.InitialBackoff)
			if err != nil || d <= 0 {
				return HuggingFaceConfig{}, huggingFaceConfigError("policy.retry.initialBackoff must be a positive duration")
			}
			cfg.Retry.InitialBackoff = d
		}
		if decl.Policy.Retry.MaxBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.MaxBackoff)
			if err != nil || d <= 0 {
				return HuggingFaceConfig{}, huggingFaceConfigError("policy.retry.maxBackoff must be a positive duration")
			}
			cfg.Retry.MaxBackoff = d
		}
	}
	if err := cfg.Validate(); err != nil {
		return HuggingFaceConfig{}, err
	}
	return cfg, nil
}

func huggingFaceConfigError(message string) *HuggingFaceError {
	return &HuggingFaceError{Code: DiagInvalidConnector, Message: message, Retryable: false}
}

func validateHuggingFaceConfigEndpoint(endpoint string, allowInsecure bool) error {
	if endpoint == "" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return huggingFaceConfigError(fmt.Sprintf("invalid Hugging Face endpoint %q", endpoint))
	}
	if u.User != nil {
		return &HuggingFaceError{Code: DiagSecretValue, Message: "Hugging Face endpoint must not embed credentials in URL userinfo; use secret references", Retryable: false}
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return huggingFaceConfigError("Hugging Face endpoint must not include a query string or fragment")
	}
	host := u.Hostname()
	if isForbiddenHost(host) {
		return huggingFaceConfigError(fmt.Sprintf("Hugging Face endpoint host %q is a link-local/cloud metadata address and is refused", host))
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowInsecure {
			return huggingFaceConfigError("plaintext http Hugging Face endpoint requires allowInsecureHttp: true")
		}
		if !isLoopbackHost(host) && host != "localhost" {
			return huggingFaceConfigError("allowInsecureHttp permits plaintext HTTP only for loopback endpoints")
		}
	default:
		return huggingFaceConfigError("Hugging Face endpoint must use https:// (or explicit loopback http with allowInsecureHttp: true)")
	}
	return nil
}

// Validate checks the endpoint, repository identity, revision, paths, and
// options. The declaration schema performs the same checks; this guards
// direct callers so unsafe endpoints/paths never reach a request.
func (c HuggingFaceConfig) Validate() error {
	if c.RepoType != "dataset" && c.RepoType != "model" {
		return huggingFaceConfigError(fmt.Sprintf("invalid repoType %q; allowed: dataset, model", c.RepoType))
	}
	if err := validateHuggingFaceRepoID(c.RepoID); err != nil {
		return huggingFaceConfigError(err.Error())
	}
	rev := c.Revision
	if rev == "" {
		rev = "main"
	}
	if err := validateHuggingFaceRevision(rev); err != nil {
		return huggingFaceConfigError(err.Error())
	}
	prefix := strings.TrimSuffix(c.Prefix, "/")
	if prefix != "" {
		if err := validateRelativePrefix(prefix, false); err != nil {
			return huggingFaceConfigError(err.Error())
		}
	}
	for _, p := range append(append([]string(nil), c.Include...), c.Exclude...) {
		if p == "" || len(p) > maxPatternLength || strings.ContainsAny(p, `/\`) || strings.Contains(p, "..") {
			return huggingFaceConfigError(fmt.Sprintf("invalid path pattern %q", p))
		}
		if _, err := pathpkg.Match(p, "x"); err != nil {
			return huggingFaceConfigError(fmt.Sprintf("invalid path glob %q: %v", p, err))
		}
	}
	if err := validateHuggingFaceConfigEndpoint(c.Endpoint, c.AllowInsecureHTTP); err != nil {
		return err
	}
	if c.MaxObjectBytes < 0 || c.MaxObjectBytes > HardMaxBytes {
		return huggingFaceConfigError(fmt.Sprintf("maxObjectBytes must be positive and at most %d", int64(HardMaxBytes)))
	}
	if c.Retry.MaxAttempts < 0 || c.Retry.MaxAttempts > 10 {
		return huggingFaceConfigError(fmt.Sprintf("retry.maxAttempts must be between 1 and 10, got %d", c.Retry.MaxAttempts))
	}
	if c.Retry.InitialBackoff < 0 || c.Retry.MaxBackoff < 0 {
		return huggingFaceConfigError("retry backoff durations must be positive")
	}
	if c.Retry.InitialBackoff > 0 && c.Retry.MaxBackoff > 0 && c.Retry.InitialBackoff > c.Retry.MaxBackoff {
		return huggingFaceConfigError("retry.initialBackoff must be <= retry.maxBackoff")
	}
	return nil
}

// HuggingFaceError is a classified Hugging Face client failure. Code matches
// the ADR 0008 error vocabulary; Message never contains credentials or
// response bodies.
type HuggingFaceError struct {
	Code       string
	Message    string
	Retryable  bool
	StatusCode int
}

func (e *HuggingFaceError) Error() string {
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
func (e *HuggingFaceError) AdapterError() *AdapterError {
	if e == nil {
		return nil
	}
	return &AdapterError{Code: e.Code, Message: e.Message, Retryable: e.Retryable}
}

// Unwrap exposes the shared AdapterError classification.
func (e *HuggingFaceError) Unwrap() error { return e.AdapterError() }

// HuggingFaceClientOptions supplies testable time/transport dependencies.
// Zero values use the wall clock, real timers, and a secure default client.
type HuggingFaceClientOptions struct {
	HTTPClient *http.Client
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
}

var errHuggingFaceRedirectRefused = errors.New("huggingface redirect refused")

// HuggingFaceClient is a Hub HTTP client bound to one connector
// configuration and one attempt's resolved credentials. It is safe for
// concurrent use.
type HuggingFaceClient struct {
	cfg        HuggingFaceConfig
	creds      Credentials
	httpClient *http.Client
	scheme     string
	endpoint   string
	basePath   string
	now        func() time.Time
	sleep      func(ctx context.Context, d time.Duration) error
}

func huggingFaceHTTPClient(original *http.Client, allowInsecure bool) *http.Client {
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
			return errHuggingFaceRedirectRefused
		}
		if len(via) == 0 {
			return nil
		}
		u := req.URL
		host := u.Hostname()
		if u.Scheme == "https" {
		} else if u.Scheme == "http" && allowInsecure && (isLoopbackHost(host) || host == "localhost") {
		} else {
			return errHuggingFaceRedirectRefused
		}
		if isForbiddenHost(host) {
			return errHuggingFaceRedirectRefused
		}
		first := via[0].URL
		sameOrigin := strings.EqualFold(first.Scheme, u.Scheme) && strings.EqualFold(first.Host, u.Host)
		if !sameOrigin {
			// Only file resolve GETs may follow a cross-origin redirect (Hub
			// LFS content is commonly served from a CDN host). Never forward
			// the bearer token or cookies to the new origin.
			if !strings.Contains(first.Path, "/resolve/") {
				return errHuggingFaceRedirectRefused
			}
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
		}
		return nil
	}
	return &c
}

// NewHuggingFaceClient validates config/credentials and builds a client. A
// missing token is valid for public repositories; tokens containing control
// characters fail closed before any request.
func NewHuggingFaceClient(cfg HuggingFaceConfig, creds Credentials, opts HuggingFaceClientOptions) (*HuggingFaceClient, error) {
	if cfg.Revision == "" {
		cfg.Revision = "main"
	}
	if cfg.Prefix != "" {
		cfg.Prefix = strings.TrimSuffix(cfg.Prefix, "/")
	}
	if cfg.MaxObjectBytes == 0 {
		cfg.MaxObjectBytes = defaultHuggingFaceMaxObjectBytes
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if strings.ContainsAny(creds.HuggingFaceToken, "\r\n\x00") {
		return nil, &HuggingFaceError{Code: "credentials_unavailable", Message: "Hugging Face token contains invalid control characters", Retryable: false}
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
	c := &HuggingFaceClient{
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
		c.endpoint = huggingFaceDefaultHost
	} else {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil || u.Host == "" {
			return nil, huggingFaceConfigError(fmt.Sprintf("invalid Hugging Face endpoint %q", cfg.Endpoint))
		}
		c.scheme = u.Scheme
		c.endpoint = u.Host
		c.basePath = strings.TrimRight(u.Path, "/")
		if c.basePath != "" && !strings.HasPrefix(c.basePath, "/") {
			c.basePath = "/" + c.basePath
		}
	}
	c.httpClient = huggingFaceHTTPClient(opts.HTTPClient, cfg.AllowInsecureHTTP)
	return c, nil
}

// NewHuggingFaceClientFromConnector builds a client from a validated
// connector declaration using credentials resolved for one attempt.
func NewHuggingFaceClientFromConnector(decl client.Connector, creds Credentials, opts HuggingFaceClientOptions) (*HuggingFaceClient, error) {
	cfg, err := HuggingFaceConfigFromConnector(decl)
	if err != nil {
		return nil, err
	}
	return NewHuggingFaceClient(cfg, creds, opts)
}

func (c *HuggingFaceClient) Config() HuggingFaceConfig { return c.cfg }

func (c *HuggingFaceClient) redact(message string) string { return c.creds.Redact(message) }

func huggingFaceRepoPlural(repoType string) string {
	if repoType == "dataset" {
		return "datasets"
	}
	return "models"
}

func hfEscapedPath(rawPath string) string {
	rawPath = strings.TrimPrefix(rawPath, "/")
	if rawPath == "" {
		return "/"
	}
	parts := strings.Split(rawPath, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return "/" + strings.Join(parts, "/")
}

func (c *HuggingFaceClient) requestURI(rawPath string, query url.Values) string {
	combined := strings.TrimRight(c.basePath, "/") + "/" + strings.TrimLeft(rawPath, "/")
	uri := hfEscapedPath(combined)
	if len(query) > 0 {
		uri += "?" + query.Encode()
	}
	return uri
}

func (c *HuggingFaceClient) apiPathPrefix() string {
	return strings.TrimRight(c.basePath, "/") + "/api/"
}

func (c *HuggingFaceClient) validateNextURI(uri string) error {
	if uri == "" || len(uri) > maxHuggingFaceNextURILen || strings.ContainsAny(uri, "\r\n\x00") {
		return &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face tree pagination link is invalid", Retryable: false}
	}
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, c.apiPathPrefix()) {
		return &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face tree pagination link is outside the configured API origin", Retryable: false}
	}
	return nil
}

var hfLinkRE = regexp.MustCompile(`<([^>]*)>([^,]*)`)

func (c *HuggingFaceClient) nextFromLinks(header, baseURL, currentURI string) (string, error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return "", nil
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", &HuggingFaceError{Code: "source_inconsistent", Message: "cannot resolve Hugging Face pagination link", Retryable: false}
	}
	for _, m := range hfLinkRE.FindAllStringSubmatch(header, -1) {
		params := strings.ToLower(m[2])
		if !strings.Contains(params, `rel="next"`) && !strings.Contains(params, "rel=next") {
			continue
		}
		ref := strings.TrimSpace(m[1])
		if ref == "" {
			return "", &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face tree pagination link is empty", Retryable: false}
		}
		u, err := base.Parse(ref)
		if err != nil {
			return "", &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face tree pagination link is invalid", Retryable: false}
		}
		if !strings.EqualFold(u.Scheme, c.scheme) || !strings.EqualFold(u.Host, c.endpoint) || isForbiddenHost(u.Hostname()) {
			return "", &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face tree pagination link changed origin", Retryable: false}
		}
		uri := u.EscapedPath()
		if u.RawQuery != "" {
			uri += "?" + u.RawQuery
		}
		if err := c.validateNextURI(uri); err != nil {
			return "", err
		}
		if uri == currentURI {
			return "", &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face tree pagination link did not advance", Retryable: false}
		}
		return uri, nil
	}
	return "", nil
}

func (c *HuggingFaceClient) backoff(attempt int) time.Duration {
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

func (c *HuggingFaceClient) classifyTransportError(err error) *HuggingFaceError {
	if errors.Is(err, errHuggingFaceRedirectRefused) {
		return &HuggingFaceError{Code: "source_unreachable", Message: "Hugging Face redirect was refused", Retryable: false}
	}
	if errors.Is(err, context.Canceled) {
		return &HuggingFaceError{Code: "cancelled", Message: "Hugging Face request cancelled", Retryable: false}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &HuggingFaceError{Code: "source_timeout", Message: "Hugging Face request timed out", Retryable: true}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &HuggingFaceError{Code: "source_timeout", Message: "Hugging Face request timed out", Retryable: true}
	}
	msg := c.redact("Hugging Face request failed: " + err.Error())
	return &HuggingFaceError{Code: "source_unreachable", Message: msg, Retryable: true}
}

func classifyHuggingFaceStatus(status int, kind string) *HuggingFaceError {
	base := fmt.Sprintf("Hugging Face request failed (status %d)", status)
	mk := func(code, msg string, retry bool) *HuggingFaceError {
		return &HuggingFaceError{Code: code, Message: msg, Retryable: retry, StatusCode: status}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return mk("auth_failed", base, false)
	case status == http.StatusTooManyRequests:
		return mk("rate_limited", base, true)
	case status == http.StatusRequestTimeout:
		return mk("source_timeout", base, true)
	case status == http.StatusNotFound:
		if kind == "file" {
			return mk("source_changed", "Hugging Face file changed or disappeared: "+base, true)
		}
		return mk(DiagInvalidConnector, "Hugging Face repository or revision does not exist: "+base, false)
	case status == http.StatusConflict:
		return mk("source_inconsistent", base, true)
	case status >= 500:
		return mk("source_unreachable", base, true)
	case status >= 400:
		return mk(DiagInvalidConnector, base, false)
	default:
		return mk("source_unreachable", base, true)
	}
}

// doRequest executes a GET with bounded retries. kind is "metadata" or
// "file" and only affects status classification (a missing file is a
// retryable source change, while a missing repository/revision is invalid).
func (c *HuggingFaceClient) doRequest(ctx context.Context, method, requestURI, kind string, validate func(*http.Response) error) (*http.Response, error) {
	requestURL := c.scheme + "://" + c.endpoint + requestURI
	maxAttempts := c.cfg.Retry.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr *HuggingFaceError
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, c.classifyTransportError(err)
		}
		req, err := http.NewRequestWithContext(ctx, method, requestURL, nil)
		if err != nil {
			return nil, &HuggingFaceError{Code: DiagInvalidConnector, Message: c.redact("cannot build Hugging Face request: " + err.Error()), Retryable: false}
		}
		if c.creds.HuggingFaceToken != "" {
			req.Header.Set("Authorization", "Bearer "+c.creds.HuggingFaceToken)
		}
		req.Header.Set("Accept", "application/json, application/octet-stream")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			he := c.classifyTransportError(err)
			lastErr = he
			if he.Retryable && attempt < maxAttempts && ctx.Err() == nil {
				if sleepErr := c.sleep(ctx, c.backoff(attempt)); sleepErr != nil {
					return nil, c.classifyTransportError(sleepErr)
				}
				continue
			}
			return nil, he
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if validate != nil {
				if verr := validate(resp); verr != nil {
					_ = resp.Body.Close()
					var he *HuggingFaceError
					if errors.As(verr, &he) {
						he.Message = c.redact(he.Message)
						lastErr = he
						if he.Retryable && attempt < maxAttempts && ctx.Err() == nil {
							if sleepErr := c.sleep(ctx, c.backoff(attempt)); sleepErr != nil {
								return nil, c.classifyTransportError(sleepErr)
							}
							continue
						}
						return nil, he
					}
					return nil, verr
				}
			}
			return resp, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxHuggingFaceErrorBytes))
		_ = resp.Body.Close()
		he := classifyHuggingFaceStatus(resp.StatusCode, kind)
		he.Message = c.redact(he.Message)
		lastErr = he
		if he.Retryable && attempt < maxAttempts && ctx.Err() == nil {
			if sleepErr := c.sleep(ctx, c.backoff(attempt)); sleepErr != nil {
				return nil, c.classifyTransportError(sleepErr)
			}
			continue
		}
		return nil, he
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, &HuggingFaceError{Code: "source_unreachable", Message: "Hugging Face request failed", Retryable: true}
}

func isHuggingFaceCommitSHA(sha string) bool {
	return hfCommitSHA1RE.MatchString(sha)
}

// HuggingFaceRevision is a resolved immutable Hub commit.
type HuggingFaceRevision struct {
	ID  string
	SHA string
}

// ResolveRevision resolves the configured branch/tag/commit revision to an
// immutable 40-hex Hub commit SHA. All listing and file reads are pinned to
// the resolved SHA.
func (c *HuggingFaceClient) ResolveRevision(ctx context.Context) (HuggingFaceRevision, error) {
	rawPath := "/api/" + huggingFaceRepoPlural(c.cfg.RepoType) + "/" + c.cfg.RepoID + "/revision/" + c.cfg.Revision
	resp, err := c.doRequest(ctx, http.MethodGet, c.requestURI(rawPath, nil), "metadata", nil)
	if err != nil {
		return HuggingFaceRevision{}, err
	}
	defer resp.Body.Close()
	body, err := readBoundedBody(resp.Body, maxHuggingFaceResponseBytes)
	if err != nil {
		return HuggingFaceRevision{}, &HuggingFaceError{Code: "source_inconsistent", Message: c.redact("cannot read Hugging Face revision response: " + err.Error()), Retryable: true}
	}
	var doc struct {
		ID  string `json:"id"`
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return HuggingFaceRevision{}, &HuggingFaceError{Code: "source_inconsistent", Message: "invalid Hugging Face revision response", Retryable: true}
	}
	sha := strings.ToLower(strings.TrimSpace(doc.SHA))
	if !isHuggingFaceCommitSHA(sha) {
		return HuggingFaceRevision{}, &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face revision response is missing a valid commit sha", Retryable: true}
	}
	if doc.ID != "" && !strings.EqualFold(strings.TrimSpace(doc.ID), c.cfg.RepoID) {
		return HuggingFaceRevision{}, &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face revision response repository identity does not match source.repoId", Retryable: false}
	}
	return HuggingFaceRevision{ID: c.cfg.RepoID, SHA: sha}, nil
}

// HuggingFaceListEntry is one file or directory entry from a tree listing.
type HuggingFaceListEntry struct {
	Type      string
	Path      string
	OID       string
	Size      int64
	LFSSHA256 string
}

// HuggingFaceListPage is one tree listing page. NextURI is a validated
// same-origin API request URI when more pages exist.
type HuggingFaceListPage struct {
	Entries []HuggingFaceListEntry
	NextURI string
}

// ListTree fetches one revision-pinned recursive tree page. nextURI is empty
// for the first page or the value returned by a previous page's NextURI.
func (c *HuggingFaceClient) ListTree(ctx context.Context, revisionSHA, nextURI string) (HuggingFaceListPage, error) {
	if !isHuggingFaceCommitSHA(revisionSHA) {
		return HuggingFaceListPage{}, huggingFaceConfigError("Hugging Face tree listing requires a pinned commit sha")
	}
	var requestURI string
	if nextURI == "" {
		rawPath := "/api/" + huggingFaceRepoPlural(c.cfg.RepoType) + "/" + c.cfg.RepoID + "/tree/" + revisionSHA
		query := url.Values{}
		query.Set("recursive", "true")
		query.Set("expand", "false")
		requestURI = c.requestURI(rawPath, query)
	} else {
		if err := c.validateNextURI(nextURI); err != nil {
			return HuggingFaceListPage{}, err
		}
		requestURI = nextURI
	}
	requestURL := c.scheme + "://" + c.endpoint + requestURI
	resp, err := c.doRequest(ctx, http.MethodGet, requestURI, "metadata", nil)
	if err != nil {
		return HuggingFaceListPage{}, err
	}
	defer resp.Body.Close()
	body, err := readBoundedBody(resp.Body, maxHuggingFaceResponseBytes)
	if err != nil {
		return HuggingFaceListPage{}, &HuggingFaceError{Code: "source_inconsistent", Message: c.redact("cannot read Hugging Face tree response: " + err.Error()), Retryable: true}
	}
	var rawEntries []struct {
		Type string `json:"type"`
		Path string `json:"path"`
		Size *int64 `json:"size"`
		OID  string `json:"oid"`
		LFS  *struct {
			OID  string `json:"oid"`
			Size *int64 `json:"size"`
		} `json:"lfs"`
	}
	if err := json.Unmarshal(body, &rawEntries); err != nil {
		return HuggingFaceListPage{}, &HuggingFaceError{Code: "source_inconsistent", Message: "invalid Hugging Face tree response", Retryable: true}
	}
	page := HuggingFaceListPage{Entries: make([]HuggingFaceListEntry, 0, len(rawEntries))}
	for _, re := range rawEntries {
		typ := strings.ToLower(strings.TrimSpace(re.Type))
		switch typ {
		case "directory":
			continue
		case "file", "":
		default:
			return HuggingFaceListPage{}, &HuggingFaceError{Code: "source_inconsistent", Message: fmt.Sprintf("Hugging Face tree contains unsupported entry type %q", typ), Retryable: false}
		}
		if re.Path == "" {
			return HuggingFaceListPage{}, &HuggingFaceError{Code: "source_inconsistent", Message: "Hugging Face tree entry is missing a path", Retryable: true}
		}
		var size int64
		haveSize := false
		if re.Size != nil {
			size = *re.Size
			haveSize = true
		}
		var lfsSHA string
		if re.LFS != nil {
			lfsSHA = strings.ToLower(strings.TrimSpace(re.LFS.OID))
			if !isSHA256Hex(lfsSHA) {
				return HuggingFaceListPage{}, &HuggingFaceError{Code: "source_inconsistent", Message: fmt.Sprintf("Hugging Face tree entry %q has an invalid LFS digest", boundedKey(re.Path)), Retryable: true}
			}
			if re.LFS.Size != nil {
				if *re.LFS.Size < 0 || (haveSize && size != *re.LFS.Size) {
					return HuggingFaceListPage{}, &HuggingFaceError{Code: "source_inconsistent", Message: fmt.Sprintf("Hugging Face tree entry %q has inconsistent LFS size metadata", boundedKey(re.Path)), Retryable: true}
				}
				if !haveSize {
					size = *re.LFS.Size
					haveSize = true
				}
			}
		}
		if !haveSize || size < 0 {
			return HuggingFaceListPage{}, &HuggingFaceError{Code: "source_inconsistent", Message: fmt.Sprintf("Hugging Face tree entry %q is missing a valid size", boundedKey(re.Path)), Retryable: true}
		}
		oid := strings.TrimSpace(re.OID)
		if len(oid) > 128 || strings.ContainsAny(oid, "\r\n\x00") {
			return HuggingFaceListPage{}, &HuggingFaceError{Code: "source_inconsistent", Message: fmt.Sprintf("Hugging Face tree entry %q has an invalid object id", boundedKey(re.Path)), Retryable: true}
		}
		page.Entries = append(page.Entries, HuggingFaceListEntry{
			Type:      "file",
			Path:      re.Path,
			OID:       oid,
			Size:      size,
			LFSSHA256: lfsSHA,
		})
	}
	next, err := c.nextFromLinks(resp.Header.Get("Link"), requestURL, requestURI)
	if err != nil {
		return HuggingFaceListPage{}, err
	}
	page.NextURI = next
	return page, nil
}

// HuggingFaceObjectRef identifies one revision-pinned file to fetch.
type HuggingFaceObjectRef struct {
	RepoPath  string
	Revision  string // resolved commit SHA
	Size      int64
	LFSSHA256 string
}

// HuggingFaceDownloaded is the verified result of a streamed file GET.
type HuggingFaceDownloaded struct {
	RepoPath string
	Size     int64
	SHA256   string
}

// HuggingFaceObjectReader streams file bytes while computing SHA-256 and
// enforcing planned size/digest bounds. Any mismatch surfaces on Read as a
// classified source_changed error so staging never commits unverified bytes.
type HuggingFaceObjectReader struct {
	body     io.ReadCloser
	ref      HuggingFaceObjectRef
	maxBytes int64
	hasher   hash.Hash
	n        int64
	finished bool
	finalErr error
	closed   bool
}

func (r *HuggingFaceObjectReader) Read(p []byte) (int, error) {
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
			r.finalErr = &HuggingFaceError{Code: "bounds_exceeded", Message: fmt.Sprintf("Hugging Face file %q exceeds maxObjectBytes (%d)", boundedKey(r.ref.RepoPath), r.maxBytes), Retryable: false}
			return 0, r.finalErr
		}
		_, _ = r.hasher.Write(p[:n])
	}
	if err == io.EOF {
		r.finished = true
		if r.ref.Size >= 0 && r.n != r.ref.Size {
			r.finalErr = &HuggingFaceError{Code: "source_changed", Message: fmt.Sprintf("Hugging Face file %q size changed while reading (planned %d, read %d)", boundedKey(r.ref.RepoPath), r.ref.Size, r.n), Retryable: true}
			return n, r.finalErr
		}
		if r.ref.LFSSHA256 != "" && !strings.EqualFold(r.SHA256(), r.ref.LFSSHA256) {
			r.finalErr = &HuggingFaceError{Code: "source_changed", Message: fmt.Sprintf("Hugging Face file %q content digest changed", boundedKey(r.ref.RepoPath)), Retryable: true}
			return n, r.finalErr
		}
		return n, io.EOF
	}
	if err != nil {
		if r.finalErr == nil {
			r.finalErr = &HuggingFaceError{Code: "source_unreachable", Message: "Hugging Face file stream failed", Retryable: true}
		}
		return n, r.finalErr
	}
	return n, nil
}

func (r *HuggingFaceObjectReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	return r.body.Close()
}

// SHA256 returns the lowercase hex digest of bytes read so far.
func (r *HuggingFaceObjectReader) SHA256() string {
	return hex.EncodeToString(r.hasher.Sum(nil))
}

// Downloaded returns metadata for a fully read file.
func (r *HuggingFaceObjectReader) Downloaded() HuggingFaceDownloaded {
	return HuggingFaceDownloaded{RepoPath: r.ref.RepoPath, Size: r.n, SHA256: r.SHA256()}
}

// OpenFile opens a streaming, revision-pinned file GET. Redirects that change
// origin are allowed only for resolve GETs and drop the bearer token.
func (c *HuggingFaceClient) OpenFile(ctx context.Context, ref HuggingFaceObjectRef) (*HuggingFaceObjectReader, error) {
	if err := validateSafeRelativeFile(ref.RepoPath); err != nil {
		return nil, huggingFaceConfigError("invalid Hugging Face file path: " + err.Error())
	}
	if !isHuggingFaceCommitSHA(ref.Revision) {
		return nil, huggingFaceConfigError("Hugging Face file fetch requires a pinned commit sha")
	}
	if ref.Size < 0 {
		return nil, huggingFaceConfigError("Hugging Face file size is invalid")
	}
	if ref.LFSSHA256 != "" && !isSHA256Hex(ref.LFSSHA256) {
		return nil, huggingFaceConfigError("Hugging Face file LFS digest is invalid")
	}
	if c.cfg.MaxObjectBytes > 0 && ref.Size > c.cfg.MaxObjectBytes {
		return nil, &HuggingFaceError{Code: "bounds_exceeded", Message: fmt.Sprintf("Hugging Face file %q size %d exceeds maxObjectBytes (%d)", boundedKey(ref.RepoPath), ref.Size, c.cfg.MaxObjectBytes), Retryable: false}
	}
	var rawPath string
	if c.cfg.RepoType == "dataset" {
		rawPath = "/datasets/" + c.cfg.RepoID + "/resolve/" + ref.Revision + "/" + ref.RepoPath
	} else {
		rawPath = "/" + c.cfg.RepoID + "/resolve/" + ref.Revision + "/" + ref.RepoPath
	}
	validate := func(resp *http.Response) error {
		if resp.StatusCode != http.StatusOK {
			return &HuggingFaceError{Code: "source_inconsistent", Message: fmt.Sprintf("Hugging Face file response returned status %d", resp.StatusCode), Retryable: true}
		}
		if resp.ContentLength >= 0 && ref.Size >= 0 && resp.ContentLength != ref.Size {
			return &HuggingFaceError{Code: "source_changed", Message: fmt.Sprintf("Hugging Face file %q size changed (planned %d, response %d)", boundedKey(ref.RepoPath), ref.Size, resp.ContentLength), Retryable: true}
		}
		if c.cfg.MaxObjectBytes > 0 && resp.ContentLength > c.cfg.MaxObjectBytes {
			return &HuggingFaceError{Code: "bounds_exceeded", Message: fmt.Sprintf("Hugging Face file %q exceeds maxObjectBytes (%d)", boundedKey(ref.RepoPath), c.cfg.MaxObjectBytes), Retryable: false}
		}
		return nil
	}
	resp, err := c.doRequest(ctx, http.MethodGet, c.requestURI(rawPath, nil), "file", validate)
	if err != nil {
		return nil, err
	}
	return &HuggingFaceObjectReader{
		body:     resp.Body,
		ref:      ref,
		maxBytes: c.cfg.MaxObjectBytes,
		hasher:   sha256.New(),
	}, nil
}
