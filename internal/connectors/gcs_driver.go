package connectors

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/client"
)

// Google Cloud Storage native JSON API driver. The driver handles service
// account OAuth2 JWT-bearer token exchange (in memory per attempt), bounded
// listing pagination with pageToken/nextPageToken, generation-pinned or
// ETag-detected object GETs, and uniform error classification. The shared
// object-store adapter provides scan/manifest/staging/commit semantics.

const (
	gcsProviderName    = "gcs"
	defaultGCSEndpoint = "https://storage.googleapis.com"
	defaultGCSTokenURI = "https://oauth2.googleapis.com/token"
	gcsReadOnlyScope   = "https://www.googleapis.com/auth/devstorage.read_only"
	gcsMaxListPageSize = 1000
)

// GCSDriver implements ObjectStoreDriver for gcs.
type GCSDriver struct{}

func NewGCSDriver() *GCSDriver { return &GCSDriver{} }

func (d *GCSDriver) Type() string { return gcsProviderName }

func (d *GCSDriver) Capabilities() ObjectCapabilities {
	return ObjectCapabilities{
		VersionIdentity:  true,
		DeleteMarkers:    false,
		VersionedListing: false,
		ResumableListing: true,
		Checksums:        []string{"md5", "etag"},
		ConditionalGet:   true,
		MaxObjectBytes:   HardMaxBytes,
	}
}

func gcsConfigError(message string) *ObjectStoreError {
	return &ObjectStoreError{Code: DiagInvalidConnector, Message: message, Retryable: false}
}

// GCSConfigFromConnector derives and validates the non-secret object-store
// configuration for a gcs connector declaration.
func GCSConfigFromConnector(decl client.Connector) (ObjectStoreConfig, error) {
	if decl.Source.Type != gcsProviderName {
		return ObjectStoreConfig{}, gcsConfigError(fmt.Sprintf("connector source type %q is not gcs", decl.Source.Type))
	}
	src := decl.Source
	cfg := ObjectStoreConfig{
		Provider:          gcsProviderName,
		Project:           src.Project,
		Endpoint:          src.Endpoint,
		Bucket:            src.Bucket,
		Prefix:            src.Prefix,
		Include:           append([]string(nil), src.Include...),
		Exclude:           append([]string(nil), src.Exclude...),
		Versioning:        src.Versioning,
		VersioningState:   "generation",
		ListingMode:       "objects",
		OnDelete:          src.OnDelete,
		MaxObjectBytes:    src.MaxObjectBytes,
		AllowInsecureHTTP: src.AllowInsecureHTTP,
	}
	if cfg.Versioning == "" {
		cfg.Versioning = "auto"
	}
	if cfg.OnDelete == "" {
		cfg.OnDelete = "delete"
	}
	if cfg.MaxObjectBytes == 0 {
		cfg.MaxObjectBytes = defaultObjectMaxObjectBytes
	}
	if code, msg := validateCloudEndpoint(cfg.Endpoint, cfg.AllowInsecureHTTP, "GCS"); code != "" {
		if code == DiagSecretValue {
			return ObjectStoreConfig{}, &ObjectStoreError{Code: DiagSecretValue, Message: msg, Retryable: false}
		}
		return ObjectStoreConfig{}, gcsConfigError(msg)
	}
	if cfg.Project == "" {
		return ObjectStoreConfig{}, gcsConfigError("source.project is required")
	}
	if len(cfg.Project) > 128 || !gcsProjectRE.MatchString(cfg.Project) {
		return ObjectStoreConfig{}, gcsConfigError(fmt.Sprintf("invalid GCS project %q", cfg.Project))
	}
	if cfg.Bucket == "" {
		return ObjectStoreConfig{}, gcsConfigError("source.bucket is required")
	}
	if len(cfg.Bucket) > 222 || len(cfg.Bucket) < 3 || !gcsBucketRE.MatchString(cfg.Bucket) || strings.Contains(cfg.Bucket, "..") {
		return ObjectStoreConfig{}, gcsConfigError(fmt.Sprintf("invalid GCS bucket name %q", cfg.Bucket))
	}
	switch cfg.Versioning {
	case "auto", "required":
		cfg.VersioningState = "generation"
	case "disabled":
		cfg.VersioningState = "etag"
	default:
		return ObjectStoreConfig{}, gcsConfigError(fmt.Sprintf("invalid versioning mode %q; allowed: auto, required, disabled", cfg.Versioning))
	}
	a := src.Auth
	if a == nil {
		return ObjectStoreConfig{}, gcsConfigError("source.auth is required for gcs sources")
	}
	if a.Mode != "serviceAccount" {
		return ObjectStoreConfig{}, gcsConfigError(fmt.Sprintf("invalid GCS auth.mode %q; allowed: serviceAccount", a.Mode))
	}
	if a.Credentials == nil || strings.TrimSpace(a.Credentials.SecretRef) == "" {
		return ObjectStoreConfig{}, gcsConfigError("source.auth.credentials.secretRef is required for GCS serviceAccount auth")
	}
	cfg.AuthMode = a.Mode
	retry, err := objectRetryPolicyFromDecl(decl)
	if err != nil {
		return ObjectStoreConfig{}, err
	}
	cfg.Retry = retry
	if err := validateObjectCommonConfig(cfg); err != nil {
		return ObjectStoreConfig{}, err
	}
	return cfg, nil
}

func (d *GCSDriver) ConfigFromConnector(decl client.Connector) (ObjectStoreConfig, error) {
	return GCSConfigFromConnector(decl)
}

type gcsServiceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
	Type        string `json:"type"`
}

type gcsSigner struct {
	email      string
	privateKey *rsa.PrivateKey
	tokenURI   string
}

// GCSClient is an authenticated GCS JSON API client bound to one connector
// configuration and one attempt's resolved credentials. Tokens are cached in
// memory only and never persisted or logged.
type GCSClient struct {
	cfg        ObjectStoreConfig
	creds      Credentials
	signer     *gcsSigner
	httpClient *http.Client
	scheme     string
	host       string
	basePath   string
	tokenURI   string
	now        func() time.Time
	sleep      func(context.Context, time.Duration) error

	mu          sync.Mutex
	token       string
	tokenExpiry time.Time
}

// NewGCSClient validates configuration and service-account credential
// material and builds a client. Credential parsing failures are reported as
// credentials_unavailable before any source request.
func NewGCSClient(cfg ObjectStoreConfig, creds Credentials, opts ObjectClientOptions) (*GCSClient, error) {
	if cfg.Provider == "" {
		cfg.Provider = gcsProviderName
	}
	if cfg.Provider != gcsProviderName {
		return nil, gcsConfigError(fmt.Sprintf("object-store config provider %q is not gcs", cfg.Provider))
	}
	if cfg.Versioning == "" {
		cfg.Versioning = "auto"
	}
	if cfg.OnDelete == "" {
		cfg.OnDelete = "delete"
	}
	if cfg.MaxObjectBytes == 0 {
		cfg.MaxObjectBytes = defaultObjectMaxObjectBytes
	}
	if cfg.VersioningState == "" {
		if cfg.Versioning == "disabled" {
			cfg.VersioningState = "etag"
		} else {
			cfg.VersioningState = "generation"
		}
	}
	if cfg.ListingMode == "" {
		cfg.ListingMode = "objects"
	}
	if err := validateObjectCommonConfig(cfg); err != nil {
		return nil, err
	}
	if code, msg := validateCloudEndpoint(cfg.Endpoint, cfg.AllowInsecureHTTP, "GCS"); code != "" {
		if code == DiagSecretValue {
			return nil, &ObjectStoreError{Code: DiagSecretValue, Message: msg, Retryable: false}
		}
		return nil, gcsConfigError(msg)
	}
	if cfg.Project == "" || len(cfg.Project) > 128 || !gcsProjectRE.MatchString(cfg.Project) {
		return nil, gcsConfigError("invalid GCS project")
	}
	if cfg.Bucket == "" || len(cfg.Bucket) > 222 || len(cfg.Bucket) < 3 || !gcsBucketRE.MatchString(cfg.Bucket) || strings.Contains(cfg.Bucket, "..") {
		return nil, gcsConfigError("invalid GCS bucket")
	}
	if cfg.AuthMode == "" {
		cfg.AuthMode = "serviceAccount"
	}
	if cfg.AuthMode != "serviceAccount" {
		return nil, gcsConfigError(fmt.Sprintf("invalid GCS auth.mode %q; allowed: serviceAccount", cfg.AuthMode))
	}
	if strings.TrimSpace(creds.GCSServiceAccountJSON) == "" {
		return nil, &ObjectStoreError{Code: "credentials_unavailable", Message: "GCS service account credential is required", Retryable: false}
	}
	signer, err := parseGCSServiceAccount(creds.GCSServiceAccountJSON)
	if err != nil {
		return nil, &ObjectStoreError{Code: "credentials_unavailable", Message: "GCS service account credential is malformed", Retryable: false}
	}

	c := &GCSClient{
		cfg:    cfg,
		creds:  creds,
		signer: signer,
		now:    opts.Now,
		sleep:  opts.Sleep,
	}
	if c.now == nil {
		c.now = time.Now
	}
	c.httpClient = objectHTTPClient(opts.HTTPClient)

	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = defaultGCSEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return nil, gcsConfigError(fmt.Sprintf("invalid GCS endpoint %q", endpoint))
	}
	c.scheme = u.Scheme
	c.host = u.Host
	c.basePath = strings.TrimRight(u.Path, "/")

	c.tokenURI = opts.TokenEndpoint
	if c.tokenURI == "" {
		c.tokenURI = defaultGCSTokenURI
	}
	if err := validateInternalTokenEndpoint(c.tokenURI); err != nil {
		return nil, gcsConfigError("invalid GCS token endpoint")
	}
	return c, nil
}

func validateInternalTokenEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid token endpoint")
	}
	if isForbiddenHost(u.Hostname()) {
		return fmt.Errorf("forbidden token endpoint host")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) || u.Hostname() == "localhost" {
			return nil
		}
		return fmt.Errorf("plaintext token endpoint is loopback-only")
	default:
		return fmt.Errorf("invalid token endpoint scheme")
	}
}

func parseGCSServiceAccount(raw string) (*gcsSigner, error) {
	var sa gcsServiceAccount
	if err := json.Unmarshal([]byte(raw), &sa); err != nil {
		return nil, fmt.Errorf("invalid service account JSON")
	}
	if sa.Type != "" && sa.Type != "service_account" {
		return nil, fmt.Errorf("unsupported service account type")
	}
	if strings.TrimSpace(sa.ClientEmail) == "" || !strings.Contains(sa.ClientEmail, "@") || strings.ContainsAny(sa.ClientEmail, "\r\n\x00") {
		return nil, fmt.Errorf("missing client_email")
	}
	if sa.TokenURI != "" && sa.TokenURI != defaultGCSTokenURI && sa.TokenURI != "https://accounts.google.com/o/oauth2/token" {
		return nil, fmt.Errorf("unsupported token_uri")
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return nil, fmt.Errorf("invalid private_key PEM")
	}
	var key *rsa.PrivateKey
	if parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("private_key is not RSA")
		}
		key = rsaKey
	} else if parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = parsed
	} else {
		return nil, fmt.Errorf("invalid private_key")
	}
	return &gcsSigner{email: sa.ClientEmail, privateKey: key, tokenURI: defaultGCSTokenURI}, nil
}

func (c *GCSClient) redact(message string) string {
	return c.creds.Redact(message)
}

func gcsBase64URL(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

// gcsJWT builds a short-lived read-only JWT assertion for Google's
// JWT-bearer OAuth2 token exchange.
func gcsJWT(email string, key *rsa.PrivateKey, audience string, now time.Time) (string, error) {
	header := map[string]string{"alg": "RS256", "typ": "JWT"}
	claims := struct {
		Iss   string `json:"iss"`
		Scope string `json:"scope"`
		Aud   string `json:"aud"`
		Iat   int64  `json:"iat"`
		Exp   int64  `json:"exp"`
	}{
		Iss:   email,
		Scope: gcsReadOnlyScope,
		Aud:   audience,
		Iat:   now.UTC().Unix(),
		Exp:   now.UTC().Add(time.Hour).Unix(),
	}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := gcsBase64URL(hb) + "." + gcsBase64URL(cb)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + gcsBase64URL(sig), nil
}

func (c *GCSClient) invalidateToken() {
	c.mu.Lock()
	c.token = ""
	c.tokenExpiry = time.Time{}
	c.mu.Unlock()
}

// ensureToken fetches or refreshes the in-memory OAuth2 access token. The
// token is never persisted; token-endpoint failures are classified with the
// shared error vocabulary and retried boundedly when retryable.
func (c *GCSClient) ensureToken(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.token != "" && now.Before(c.tokenExpiry) {
		return nil
	}
	attempts := c.cfg.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr *ObjectStoreError
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return objectCtxErrAsAdapterError(ctx, "GCS")
		}
		assertion, err := gcsJWT(c.signer.email, c.signer.privateKey, c.tokenURI, c.now())
		if err != nil {
			return &ObjectStoreError{Code: "credentials_unavailable", Message: "GCS service account assertion failed", Retryable: false}
		}
		form := url.Values{}
		form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
		form.Set("assertion", assertion)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURI, strings.NewReader(form.Encode()))
		if err != nil {
			return gcsConfigError("cannot build GCS token request")
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", "sandman-connector/1")
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			oe := objectClassifyTransportError(err, "GCS token", c.redact("GCS token request failed: "+err.Error()))
			lastErr = oe
			if oe.Retryable && attempt < attempts && ctx.Err() == nil {
				if serr := objectSleep(ctx, c.sleep, objectBackoff(c.cfg.Retry, attempt)); serr != nil {
					return objectCtxErrAsAdapterError(ctx, "GCS")
				}
				continue
			}
			return oe
		}
		body, readErr := readBoundedBody(resp.Body, maxObjectErrorBytes)
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			code := ""
			var errDoc struct {
				Error            string `json:"error"`
				ErrorDescription string `json:"error_description"`
			}
			if json.Unmarshal(body, &errDoc) == nil {
				code = sanitizeS3ProviderCode(errDoc.Error)
			}
			lastErr = classifyGCSStatus(resp.StatusCode, code, false, "GCS token exchange")
			if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				lastErr = &ObjectStoreError{Code: "auth_failed", Message: "GCS token exchange failed (status " + strconv.Itoa(resp.StatusCode) + ")", Retryable: false, StatusCode: resp.StatusCode, ProviderCode: code}
			}
			if lastErr.Retryable && attempt < attempts && ctx.Err() == nil {
				if serr := objectSleep(ctx, c.sleep, objectBackoff(c.cfg.Retry, attempt)); serr != nil {
					return objectCtxErrAsAdapterError(ctx, "GCS")
				}
				continue
			}
			return lastErr
		}
		if readErr != nil {
			oe := &ObjectStoreError{Code: "source_unreachable", Message: "GCS token response could not be read", Retryable: true}
			lastErr = oe
			if attempt < attempts && ctx.Err() == nil {
				if serr := objectSleep(ctx, c.sleep, objectBackoff(c.cfg.Retry, attempt)); serr != nil {
					return objectCtxErrAsAdapterError(ctx, "GCS")
				}
				continue
			}
			return oe
		}
		var tokenResp struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int64  `json:"expires_in"`
			TokenType   string `json:"token_type"`
		}
		if err := json.Unmarshal(body, &tokenResp); err != nil || strings.TrimSpace(tokenResp.AccessToken) == "" {
			return &ObjectStoreError{Code: "credentials_unavailable", Message: "GCS token exchange returned no usable access token", Retryable: false}
		}
		expiresIn := time.Duration(tokenResp.ExpiresIn) * time.Second
		if expiresIn <= 0 {
			expiresIn = time.Hour
		}
		refreshBefore := time.Duration(0)
		if expiresIn > 120*time.Second {
			refreshBefore = 60 * time.Second
		}
		c.token = tokenResp.AccessToken
		c.tokenExpiry = c.now().Add(expiresIn - refreshBefore)
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return &ObjectStoreError{Code: "credentials_unavailable", Message: "GCS token exchange failed", Retryable: false}
}

func (c *GCSClient) tokenValue() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

func (c *GCSClient) backoff(attempt int) time.Duration {
	return objectBackoff(c.cfg.Retry, attempt)
}

func classifyGCSStatus(status int, providerCode string, isObject bool, operation string) *ObjectStoreError {
	providerCode = sanitizeS3ProviderCode(providerCode)
	if operation == "" {
		operation = "GCS request"
	}
	base := fmt.Sprintf("%s failed (status %d", operation, status)
	if providerCode != "" {
		base += ", code " + providerCode
	}
	base += ")"
	mk := func(code, msg string, retry bool) *ObjectStoreError {
		return &ObjectStoreError{Code: code, Message: msg, Retryable: retry, StatusCode: status, ProviderCode: providerCode}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		switch providerCode {
		case "rateLimitExceeded", "userRateLimitExceeded", "quotaExceeded":
			return mk("rate_limited", base, true)
		}
		return mk("auth_failed", base, false)
	case status == http.StatusTooManyRequests:
		return mk("rate_limited", base, true)
	case status == http.StatusRequestTimeout:
		return mk("source_timeout", base, true)
	case status == http.StatusNotFound:
		if isObject {
			return mk("source_changed", operation+" object changed or disappeared: "+base, true)
		}
		return mk("invalid_connector", operation+" bucket or resource not found: "+base, false)
	case status == http.StatusPreconditionFailed || status == http.StatusConflict:
		return mk("source_changed", base, true)
	case status == http.StatusMovedPermanently || status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect:
		return mk("invalid_connector", operation+" endpoint redirected; verify the configured endpoint: "+base, false)
	case status >= 500:
		return mk("source_unreachable", base, true)
	case status >= 400:
		return mk("invalid_connector", base, false)
	default:
		return mk("source_unreachable", base, true)
	}
}

func escapeGCSPathSegments(p string) string {
	if p == "" {
		return ""
	}
	parts := strings.Split(p, "/")
	for i, part := range parts {
		if part != "" {
			parts[i] = url.PathEscape(part)
		}
	}
	return strings.Join(parts, "/")
}

func (c *GCSClient) buildURL(decodedPath, escapedPath string, query url.Values) *url.URL {
	u := &url.URL{Scheme: c.scheme, Host: c.host, Path: decodedPath, RawPath: escapedPath}
	if query != nil {
		u.RawQuery = query.Encode()
	}
	return u
}

type gcsAPIError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Errors  []struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"error"`
}

func readGCSProviderCode(body []byte) string {
	var doc gcsAPIError
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	for _, e := range doc.Error.Errors {
		if code := sanitizeS3ProviderCode(e.Reason); code != "" {
			return code
		}
	}
	if code := sanitizeS3ProviderCode(doc.Error.Status); code != "" {
		return code
	}
	return ""
}

func (c *GCSClient) doRequest(ctx context.Context, method string, decodedPath, escapedPath string, query url.Values, isObject bool, operation string, validate func(*http.Response) error) (*http.Response, error) {
	maxAttempts := c.cfg.Retry.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr *ObjectStoreError
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, objectCtxErrAsAdapterError(ctx, "GCS")
		}
		if err := c.ensureToken(ctx); err != nil {
			return nil, err
		}
		u := c.buildURL(decodedPath, escapedPath, query)
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, gcsConfigError("cannot build GCS request")
		}
		req.URL = u
		req.Header.Set("Authorization", "Bearer "+c.tokenValue())
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "sandman-connector/1")
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			oe := objectClassifyTransportError(err, "GCS", c.redact("GCS request failed: "+err.Error()))
			lastErr = oe
			if oe.Retryable && attempt < maxAttempts && ctx.Err() == nil {
				if serr := objectSleep(ctx, c.sleep, c.backoff(attempt)); serr != nil {
					return nil, objectCtxErrAsAdapterError(ctx, "GCS")
				}
				continue
			}
			return nil, oe
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if validate != nil {
				if verr := validate(resp); verr != nil {
					_ = resp.Body.Close()
					var oe *ObjectStoreError
					if errorsAsObjectError(verr, &oe) {
						oe.Message = c.redact(oe.Message)
						lastErr = oe
						if oe.Retryable && attempt < maxAttempts && ctx.Err() == nil {
							if serr := objectSleep(ctx, c.sleep, c.backoff(attempt)); serr != nil {
								return nil, objectCtxErrAsAdapterError(ctx, "GCS")
							}
							continue
						}
						return nil, oe
					}
					return nil, verr
				}
			}
			return resp, nil
		}
		body, _ := readBoundedBody(resp.Body, maxObjectErrorBytes)
		_ = resp.Body.Close()
		providerCode := readGCSProviderCode(body)
		oe := classifyGCSStatus(resp.StatusCode, providerCode, isObject, operation)
		if resp.StatusCode == http.StatusUnauthorized && attempt < maxAttempts {
			// A cached token may have expired between planning and GET; refresh
			// once within the bounded attempt budget.
			c.invalidateToken()
			lastErr = oe
			if serr := objectSleep(ctx, c.sleep, c.backoff(attempt)); serr != nil {
				return nil, objectCtxErrAsAdapterError(ctx, "GCS")
			}
			continue
		}
		oe.Message = c.redact(oe.Message)
		lastErr = oe
		if oe.Retryable && attempt < maxAttempts && ctx.Err() == nil {
			if serr := objectSleep(ctx, c.sleep, c.backoff(attempt)); serr != nil {
				return nil, objectCtxErrAsAdapterError(ctx, "GCS")
			}
			continue
		}
		return nil, oe
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, &ObjectStoreError{Code: "source_unreachable", Message: "GCS request failed", Retryable: true}
}

func errorsAsObjectError(err error, target **ObjectStoreError) bool {
	return errors.As(err, target)
}

func (c *GCSClient) listPath() (decoded, escaped string) {
	decoded = c.basePath + "/storage/v1/b/" + c.cfg.Bucket + "/o"
	escaped = escapeGCSPathSegments(c.basePath) + "/storage/v1/b/" + url.PathEscape(c.cfg.Bucket) + "/o"
	return decoded, escaped
}

func (c *GCSClient) objectPath(key string) (decoded, escaped string) {
	decoded = c.basePath + "/storage/v1/b/" + c.cfg.Bucket + "/o/" + key
	escaped = escapeGCSPathSegments(c.basePath) + "/storage/v1/b/" + url.PathEscape(c.cfg.Bucket) + "/o/" + url.PathEscape(key)
	return decoded, escaped
}

type gcsFlexString string

func (s *gcsFlexString) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || string(b) == "null" {
		*s = ""
		return nil
	}
	if b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = gcsFlexString(v)
		return nil
	}
	*s = gcsFlexString(strings.TrimSpace(string(b)))
	return nil
}

type gcsListResponse struct {
	Items []struct {
		Name       string         `json:"name"`
		Generation gcsFlexString  `json:"generation"`
		Size       *gcsFlexString `json:"size"`
		ETag       string         `json:"etag"`
		MD5Hash    string         `json:"md5Hash"`
	} `json:"items"`
	NextPageToken string `json:"nextPageToken"`
}

// List returns one bounded page of live GCS objects under the configured
// prefix. Page tokens are opaque; an invalid/expired token is marked so the
// scanner can restart the pure listing scan once.
func (c *GCSClient) List(ctx context.Context, req ObjectListRequest) (ObjectListPage, error) {
	decoded, escaped := c.listPath()
	q := url.Values{}
	q.Set("prefix", c.cfg.Prefix)
	q.Set("fields", "items(name,generation,size,etag,md5Hash),nextPageToken")
	pageSize := req.PageSize
	if pageSize <= 0 || pageSize > gcsMaxListPageSize {
		pageSize = gcsMaxListPageSize
	}
	q.Set("maxResults", fmt.Sprintf("%d", pageSize))
	if req.Cursor != "" {
		q.Set("pageToken", req.Cursor)
	}
	resp, err := c.doRequest(ctx, http.MethodGet, decoded, escaped, q, false, "GCS object listing", nil)
	if err != nil {
		if req.Cursor != "" {
			var oe *ObjectStoreError
			if errorsAsObjectError(err, &oe) && oe.StatusCode == http.StatusBadRequest {
				cp := *oe
				cp.ExpiredCursor = true
				return ObjectListPage{}, &cp
			}
		}
		return ObjectListPage{}, err
	}
	body, readErr := readBoundedBody(resp.Body, maxObjectResponseBytes)
	_ = resp.Body.Close()
	if readErr != nil {
		return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: "GCS listing response could not be read", Retryable: true}
	}
	var doc gcsListResponse
	if err := json.Unmarshal(body, &doc); err != nil {
		return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: "GCS listing response is not valid JSON", Retryable: true}
	}
	page := ObjectListPage{NextCursor: doc.NextPageToken, Items: make([]ObjectListItem, 0, len(doc.Items))}
	for _, it := range doc.Items {
		if it.Size == nil {
			return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: fmt.Sprintf("GCS listing entry %q is missing size", boundedKey(it.Name)), Retryable: true}
		}
		size, err := strconvParseInt(string(*it.Size))
		if err != nil || size < 0 {
			return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: fmt.Sprintf("GCS listing entry %q has an invalid size", boundedKey(it.Name)), Retryable: true}
		}
		versionID := string(it.Generation)
		if c.cfg.VersioningState != "generation" {
			versionID = ""
		}
		page.Items = append(page.Items, ObjectListItem{
			Key:       it.Name,
			Size:      size,
			VersionID: versionID,
			ETag:      normalizeETag(it.ETag),
			Checksum:  strings.TrimSpace(it.MD5Hash),
		})
	}
	return page, nil
}

func strconvParseInt(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty integer")
	}
	return strconv.ParseInt(s, 10, 64)
}

type gcsObjectReader struct {
	body     io.ReadCloser
	observed ObjectObserved
}

func (r *gcsObjectReader) Read(p []byte) (int, error) { return r.body.Read(p) }
func (r *gcsObjectReader) Close() error               { return r.body.Close() }
func (r *gcsObjectReader) Observed() ObjectObserved   { return r.observed }

// OpenObject streams one object, pinning generation when configured and
// verifying response-side size, generation, and ETag hints against the planned
// listing identity before returning the stream.
func (c *GCSClient) OpenObject(ctx context.Context, ref ObjectRef) (ObjectReader, error) {
	decoded, escaped := c.objectPath(ref.Key)
	q := url.Values{}
	q.Set("alt", "media")
	if c.cfg.VersioningState == "generation" && ref.VersionID != "" {
		q.Set("generation", ref.VersionID)
	}
	resp, err := c.doRequest(ctx, http.MethodGet, decoded, escaped, q, true, "GCS object download", func(resp *http.Response) error {
		if cl := strings.TrimSpace(resp.Header.Get("Content-Length")); cl != "" {
			n, err := strconvParseInt(cl)
			if err != nil || n < 0 {
				return &ObjectStoreError{Code: "source_inconsistent", Message: "GCS download returned an invalid Content-Length", Retryable: true}
			}
			if n != ref.Size {
				return &ObjectStoreError{Code: "source_changed", Message: fmt.Sprintf("GCS object %q size changed while streaming", boundedKey(ref.Key)), Retryable: true}
			}
		}
		if gen := strings.TrimSpace(resp.Header.Get("x-goog-generation")); gen != "" && ref.VersionID != "" && gen != ref.VersionID {
			return &ObjectStoreError{Code: "source_changed", Message: fmt.Sprintf("GCS object %q generation changed while streaming", boundedKey(ref.Key)), Retryable: true}
		}
		if etag := normalizeETag(resp.Header.Get("ETag")); etag != "" && ref.ETag != "" && etag != ref.ETag {
			return &ObjectStoreError{Code: "source_changed", Message: fmt.Sprintf("GCS object %q ETag changed while streaming", boundedKey(ref.Key)), Retryable: true}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	declared := int64(-1)
	if cl := strings.TrimSpace(resp.Header.Get("Content-Length")); cl != "" {
		if n, err := strconvParseInt(cl); err == nil {
			declared = n
		}
	}
	return &gcsObjectReader{
		body: resp.Body,
		observed: ObjectObserved{
			DeclaredSize: declared,
			VersionID:    strings.TrimSpace(resp.Header.Get("x-goog-generation")),
			ETag:         normalizeETag(resp.Header.Get("ETag")),
		},
	}, nil
}

func (c *GCSClient) Close() error { return nil }

// Open validates credentials, fetches an OAuth2 token eagerly (in memory),
// and returns the provider client.
func (d *GCSDriver) Open(ctx context.Context, cfg ObjectStoreConfig, creds Credentials, opts ObjectClientOptions) (ObjectClient, error) {
	c, err := NewGCSClient(cfg, creds, opts)
	if err != nil {
		return nil, err
	}
	if err := c.ensureToken(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseServiceAccountJSON is a small helper used by tests and diagnostics to
// validate service-account credential shape without exposing private-key
// material. It returns only the non-secret client email.
func ParseGCSServiceAccountEmail(raw string) (string, error) {
	signer, err := parseGCSServiceAccount(raw)
	if err != nil {
		return "", err
	}
	return signer.email, nil
}
