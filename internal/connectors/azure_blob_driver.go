package connectors

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/client"
)

// Azure Blob Storage native Blob REST driver. The driver supports SAS tokens
// (expiry/permission checked before planning), storage-account SharedKey
// signing, and Microsoft Entra ID service-principal client-credentials
// tokens (in memory per attempt). It lists live block blobs with marker
// pagination, uses ETag+size as change detectors (v1 has no immutable version
// identity), and maps provider failures into the shared connector error
// vocabulary.

const (
	azureProviderName       = "azure_blob"
	azureAPIVersion         = "2021-12-02"
	azureBlobMaxListResults = 5000
	azureDefaultTokenScope  = "https://storage.azure.com/.default"
)

// AzureBlobDriver implements ObjectStoreDriver for azure_blob.
type AzureBlobDriver struct{}

func NewAzureBlobDriver() *AzureBlobDriver { return &AzureBlobDriver{} }

func (d *AzureBlobDriver) Type() string { return azureProviderName }

func (d *AzureBlobDriver) Capabilities() ObjectCapabilities {
	return ObjectCapabilities{
		VersionIdentity:  false,
		DeleteMarkers:    false,
		VersionedListing: false,
		ResumableListing: true,
		Checksums:        []string{"md5", "etag"},
		ConditionalGet:   true,
		MaxObjectBytes:   HardMaxBytes,
	}
}

func azureConfigError(message string) *ObjectStoreError {
	return &ObjectStoreError{Code: DiagInvalidConnector, Message: message, Retryable: false}
}

// AzureBlobConfigFromConnector derives and validates the non-secret
// object-store configuration for an azure_blob connector declaration.
func AzureBlobConfigFromConnector(decl client.Connector) (ObjectStoreConfig, error) {
	if decl.Source.Type != azureProviderName {
		return ObjectStoreConfig{}, azureConfigError(fmt.Sprintf("connector source type %q is not azure_blob", decl.Source.Type))
	}
	src := decl.Source
	cfg := ObjectStoreConfig{
		Provider:          azureProviderName,
		Account:           src.Account,
		Container:         src.Container,
		Endpoint:          src.Endpoint,
		Prefix:            src.Prefix,
		Include:           append([]string(nil), src.Include...),
		Exclude:           append([]string(nil), src.Exclude...),
		Versioning:        src.Versioning,
		VersioningState:   "etag",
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
	if code, msg := validateCloudEndpoint(cfg.Endpoint, cfg.AllowInsecureHTTP, "Azure Blob"); code != "" {
		if code == DiagSecretValue {
			return ObjectStoreConfig{}, &ObjectStoreError{Code: DiagSecretValue, Message: msg, Retryable: false}
		}
		return ObjectStoreConfig{}, azureConfigError(msg)
	}
	if cfg.Endpoint != "" {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil || u.Host == "" {
			return ObjectStoreConfig{}, azureConfigError(fmt.Sprintf("invalid Azure Blob endpoint %q", cfg.Endpoint))
		}
		if strings.Trim(u.Path, "/") != "" {
			return ObjectStoreConfig{}, azureConfigError("Azure Blob endpoint must not include a path")
		}
	}
	if !azureAccountRE.MatchString(cfg.Account) {
		if cfg.Account == "" {
			return ObjectStoreConfig{}, azureConfigError("source.account is required")
		}
		return ObjectStoreConfig{}, azureConfigError(fmt.Sprintf("invalid Azure storage account %q: expected 3-24 lowercase letters or digits", cfg.Account))
	}
	if cfg.Container == "" {
		return ObjectStoreConfig{}, azureConfigError("source.container is required")
	}
	if len(cfg.Container) < 3 || len(cfg.Container) > 63 || !azureContainerRE.MatchString(cfg.Container) || strings.Contains(cfg.Container, "--") {
		return ObjectStoreConfig{}, azureConfigError(fmt.Sprintf("invalid Azure container name %q", cfg.Container))
	}
	switch cfg.Versioning {
	case "auto", "disabled":
		cfg.VersioningState = "etag"
	case "required":
		return ObjectStoreConfig{}, azureConfigError("Azure Blob driver v1 does not provide immutable version identity; versioning: required is unsupported (use auto or disabled, or the s3 source type for versioned S3-compatible storage)")
	default:
		return ObjectStoreConfig{}, azureConfigError(fmt.Sprintf("invalid versioning mode %q; allowed: auto, disabled", cfg.Versioning))
	}
	a := src.Auth
	if a == nil {
		return ObjectStoreConfig{}, azureConfigError("source.auth is required for azure_blob sources")
	}
	switch a.Mode {
	case "sas":
		if a.SAS == nil || strings.TrimSpace(a.SAS.SecretRef) == "" {
			return ObjectStoreConfig{}, azureConfigError("source.auth.sas.secretRef is required for Azure SAS auth")
		}
	case "sharedKey":
		if a.SharedKey == nil || strings.TrimSpace(a.SharedKey.SecretRef) == "" {
			return ObjectStoreConfig{}, azureConfigError("source.auth.sharedKey.secretRef is required for Azure SharedKey auth")
		}
	case "entraServicePrincipal":
		if !azureGUIDRE.MatchString(a.TenantID) {
			return ObjectStoreConfig{}, azureConfigError("source.auth.tenantId must be a UUID for entraServicePrincipal auth")
		}
		if !azureGUIDRE.MatchString(a.ClientID) {
			return ObjectStoreConfig{}, azureConfigError("source.auth.clientId must be a UUID for entraServicePrincipal auth")
		}
		if a.ClientSecret == nil || strings.TrimSpace(a.ClientSecret.SecretRef) == "" {
			return ObjectStoreConfig{}, azureConfigError("source.auth.clientSecret.secretRef is required for entraServicePrincipal auth")
		}
		cfg.TenantID = a.TenantID
		cfg.ClientID = a.ClientID
	default:
		return ObjectStoreConfig{}, azureConfigError(fmt.Sprintf("invalid Azure Blob auth.mode %q; allowed: sas, sharedKey, entraServicePrincipal", a.Mode))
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

func (d *AzureBlobDriver) ConfigFromConnector(decl client.Connector) (ObjectStoreConfig, error) {
	return AzureBlobConfigFromConnector(decl)
}

// AzureBlobClient is an authenticated Blob REST client bound to one connector
// configuration and one attempt's resolved credentials. Tokens and shared
// keys remain memory-only.
type AzureBlobClient struct {
	cfg        ObjectStoreConfig
	creds      Credentials
	httpClient *http.Client
	scheme     string
	host       string
	now        func() time.Time
	sleep      func(context.Context, time.Duration) error

	sasQuery  string
	sharedKey []byte

	tokenURI    string
	tokenScope  string
	mu          sync.Mutex
	token       string
	tokenExpiry time.Time
}

// NewAzureBlobClient validates configuration and credential material and
// builds a client. SAS expiry/permission, malformed SharedKey, and malformed
// Entra credentials fail closed with credentials_unavailable before any
// source request.
func NewAzureBlobClient(cfg ObjectStoreConfig, creds Credentials, opts ObjectClientOptions) (*AzureBlobClient, error) {
	if cfg.Provider == "" {
		cfg.Provider = azureProviderName
	}
	if cfg.Provider != azureProviderName {
		return nil, azureConfigError(fmt.Sprintf("object-store config provider %q is not azure_blob", cfg.Provider))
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
		cfg.VersioningState = "etag"
	}
	if cfg.ListingMode == "" {
		cfg.ListingMode = "objects"
	}
	if err := validateObjectCommonConfig(cfg); err != nil {
		return nil, err
	}
	if code, msg := validateCloudEndpoint(cfg.Endpoint, cfg.AllowInsecureHTTP, "Azure Blob"); code != "" {
		if code == DiagSecretValue {
			return nil, &ObjectStoreError{Code: DiagSecretValue, Message: msg, Retryable: false}
		}
		return nil, azureConfigError(msg)
	}
	if !azureAccountRE.MatchString(cfg.Account) || len(cfg.Container) < 3 || len(cfg.Container) > 63 || !azureContainerRE.MatchString(cfg.Container) || strings.Contains(cfg.Container, "--") {
		return nil, azureConfigError("invalid Azure account or container name")
	}

	c := &AzureBlobClient{
		cfg:   cfg,
		creds: creds,
		now:   opts.Now,
		sleep: opts.Sleep,
	}
	if c.now == nil {
		c.now = time.Now
	}
	c.httpClient = objectHTTPClient(opts.HTTPClient)

	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://" + cfg.Account + ".blob.core.windows.net"
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return nil, azureConfigError("invalid Azure Blob endpoint")
	}
	if strings.Trim(u.Path, "/") != "" {
		return nil, azureConfigError("Azure Blob endpoint must not include a path")
	}
	c.scheme = u.Scheme
	c.host = u.Host

	switch cfg.AuthMode {
	case "sas":
		sas, err := validateAzureSAS(creds.AzureSAS, c.now())
		if err != nil {
			return nil, err
		}
		c.sasQuery = sas
	case "sharedKey":
		if strings.TrimSpace(creds.AzureSharedKey) == "" {
			return nil, &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure storage-account shared key is required", Retryable: false}
		}
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(creds.AzureSharedKey))
		if err != nil || len(key) == 0 {
			return nil, &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure storage-account shared key is malformed", Retryable: false}
		}
		c.sharedKey = key
	case "entraServicePrincipal":
		if strings.TrimSpace(creds.AzureClientSecret) == "" {
			return nil, &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure Entra client secret is required", Retryable: false}
		}
		if !azureGUIDRE.MatchString(cfg.TenantID) || !azureGUIDRE.MatchString(cfg.ClientID) {
			return nil, azureConfigError("source.auth.tenantId and clientId must be UUIDs for entraServicePrincipal auth")
		}
		c.tokenURI = opts.TokenEndpoint
		if c.tokenURI == "" {
			c.tokenURI = "https://login.microsoftonline.com/" + url.PathEscape(cfg.TenantID) + "/oauth2/v2.0/token"
		}
		if err := validateInternalTokenEndpoint(c.tokenURI); err != nil {
			return nil, azureConfigError("invalid Azure Entra token endpoint")
		}
		c.tokenScope = azureDefaultTokenScope
	default:
		return nil, azureConfigError(fmt.Sprintf("invalid Azure Blob auth.mode %q", cfg.AuthMode))
	}
	return c, nil
}

func validateAzureSAS(raw string, now time.Time) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure SAS token is required", Retryable: false}
	}
	if strings.Contains(s, "://") || strings.ContainsAny(s, " \t\r\n\x00\"'") {
		return "", &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure SAS token is malformed", Retryable: false}
	}
	s = strings.TrimPrefix(s, "?")
	if s == "" {
		return "", &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure SAS token is malformed", Retryable: false}
	}
	vals, err := url.ParseQuery(s)
	if err != nil {
		return "", &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure SAS token is malformed", Retryable: false}
	}
	if se := strings.TrimSpace(vals.Get("se")); se != "" {
		expires, ok := parseAzureSASTime(se)
		if !ok {
			return "", &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure SAS token expiry is malformed", Retryable: false}
		}
		if !expires.After(now.UTC()) {
			return "", &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure SAS token is expired", Retryable: false}
		}
	}
	if sp := strings.TrimSpace(vals.Get("sp")); sp != "" {
		perms := strings.ToLower(sp)
		if !strings.Contains(perms, "r") || !strings.Contains(perms, "l") {
			return "", &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure SAS token must grant read and list permissions (r, l)", Retryable: false}
		}
	}
	return s, nil
}

func parseAzureSASTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.0000000Z07:00",
		"2006-01-02T15:04Z07:00",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func (c *AzureBlobClient) redact(message string) string {
	out := c.creds.Redact(message)
	if c.sasQuery != "" {
		out = strings.ReplaceAll(out, c.sasQuery, "[REDACTED]")
		if decoded, err := url.QueryUnescape(c.sasQuery); err == nil && decoded != "" {
			out = strings.ReplaceAll(out, decoded, "[REDACTED]")
		}
	}
	return out
}

func (c *AzureBlobClient) invalidateToken() {
	c.mu.Lock()
	c.token = ""
	c.tokenExpiry = time.Time{}
	c.mu.Unlock()
}

func (c *AzureBlobClient) tokenValue() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

func (c *AzureBlobClient) ensureToken(ctx context.Context) error {
	if c.cfg.AuthMode != "entraServicePrincipal" {
		return nil
	}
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
			return objectCtxErrAsAdapterError(ctx, "Azure Blob")
		}
		form := url.Values{}
		form.Set("grant_type", "client_credentials")
		form.Set("client_id", c.cfg.ClientID)
		form.Set("client_secret", c.creds.AzureClientSecret)
		form.Set("scope", c.tokenScope)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURI, strings.NewReader(form.Encode()))
		if err != nil {
			return azureConfigError("cannot build Azure Entra token request")
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", "sandman-connector/1")
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			oe := objectClassifyTransportError(err, "Azure Blob token", c.redact("Azure Blob token request failed: "+err.Error()))
			lastErr = oe
			if oe.Retryable && attempt < attempts && ctx.Err() == nil {
				if serr := objectSleep(ctx, c.sleep, objectBackoff(c.cfg.Retry, attempt)); serr != nil {
					return objectCtxErrAsAdapterError(ctx, "Azure Blob")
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
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &errDoc) == nil {
				code = sanitizeS3ProviderCode(errDoc.Error)
			}
			lastErr = classifyAzureStatus(resp.StatusCode, code, false, "Azure Blob token exchange")
			if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				lastErr = &ObjectStoreError{Code: "auth_failed", Message: "Azure Entra token exchange failed (status " + strconv.Itoa(resp.StatusCode) + ")", Retryable: false, StatusCode: resp.StatusCode, ProviderCode: code}
			}
			if lastErr.Retryable && attempt < attempts && ctx.Err() == nil {
				if serr := objectSleep(ctx, c.sleep, objectBackoff(c.cfg.Retry, attempt)); serr != nil {
					return objectCtxErrAsAdapterError(ctx, "Azure Blob")
				}
				continue
			}
			return lastErr
		}
		if readErr != nil {
			oe := &ObjectStoreError{Code: "source_unreachable", Message: "Azure Blob token response could not be read", Retryable: true}
			lastErr = oe
			if attempt < attempts && ctx.Err() == nil {
				if serr := objectSleep(ctx, c.sleep, objectBackoff(c.cfg.Retry, attempt)); serr != nil {
					return objectCtxErrAsAdapterError(ctx, "Azure Blob")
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
			return &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure Entra token exchange returned no usable access token", Retryable: false}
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
	return &ObjectStoreError{Code: "credentials_unavailable", Message: "Azure Entra token exchange failed", Retryable: false}
}

func (c *AzureBlobClient) backoff(attempt int) time.Duration {
	return objectBackoff(c.cfg.Retry, attempt)
}

func classifyAzureStatus(status int, providerCode string, isObject bool, operation string) *ObjectStoreError {
	providerCode = sanitizeS3ProviderCode(providerCode)
	if operation == "" {
		operation = "Azure Blob request"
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
		return mk("auth_failed", base, false)
	case status == http.StatusTooManyRequests:
		return mk("rate_limited", base, true)
	case status == http.StatusRequestTimeout:
		return mk("source_timeout", base, true)
	case status == http.StatusNotFound:
		if isObject {
			return mk("source_changed", operation+" blob changed or disappeared: "+base, true)
		}
		return mk("invalid_connector", operation+" container or resource not found: "+base, false)
	case status == http.StatusPreconditionFailed || status == http.StatusRequestedRangeNotSatisfiable:
		return mk("source_changed", base, true)
	case status == http.StatusConflict:
		return mk("source_inconsistent", base, true)
	case status == http.StatusMovedPermanently || status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect:
		return mk("invalid_connector", operation+" endpoint redirected; verify the configured endpoint: "+base, false)
	case status >= 500:
		switch providerCode {
		case "ServerBusy", "OperationTimedOut":
			return mk("rate_limited", base, true)
		}
		return mk("source_unreachable", base, true)
	case status >= 400:
		return mk("invalid_connector", base, false)
	default:
		return mk("source_unreachable", base, true)
	}
}

func (c *AzureBlobClient) requestPath(kind string, key string) (decoded, escaped string) {
	container := "/" + c.cfg.Container
	switch kind {
	case "blob":
		decoded = container + "/" + key
		escaped = "/" + url.PathEscape(c.cfg.Container) + "/" + escapeAzureBlobKey(key)
	default:
		decoded = container
		escaped = "/" + url.PathEscape(c.cfg.Container)
	}
	return decoded, escaped
}

func escapeAzureBlobKey(key string) string {
	parts := strings.Split(key, "/")
	for i, part := range parts {
		if part != "" {
			parts[i] = url.PathEscape(part)
		}
	}
	return strings.Join(parts, "/")
}

func (c *AzureBlobClient) buildURL(decodedPath, escapedPath string, query url.Values) *url.URL {
	u := &url.URL{Scheme: c.scheme, Host: c.host, Path: decodedPath, RawPath: escapedPath}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	if c.sasQuery != "" {
		if u.RawQuery == "" {
			u.RawQuery = c.sasQuery
		} else {
			u.RawQuery = u.RawQuery + "&" + c.sasQuery
		}
	}
	return u
}

func azureCanonicalizedHeaders(h http.Header) string {
	keys := make([]string, 0)
	lower := map[string]string{}
	for k, vals := range h {
		lk := strings.ToLower(k)
		if !strings.HasPrefix(lk, "x-ms-") {
			continue
		}
		if _, seen := lower[lk]; !seen {
			keys = append(keys, lk)
		}
		lower[lk] = strings.TrimSpace(strings.Join(vals, ","))
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte(':')
		b.WriteString(lower[k])
		b.WriteByte('\n')
	}
	return b.String()
}

// azureSharedKeySignature computes the SharedKey Authorization header value
// for a Blob REST request using the documented StringToSign layout for API
// version 2015-02-21 and later.
func azureSharedKeySignature(method string, h http.Header, resourcePath string, query url.Values, account string, key []byte) string {
	contentLength := strings.TrimSpace(h.Get("Content-Length"))
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodDelete {
		contentLength = ""
	}
	lines := []string{
		method,
		h.Get("Content-Encoding"),
		h.Get("Content-Language"),
		contentLength,
		h.Get("Content-MD5"),
		h.Get("Content-Type"),
		h.Get("Date"),
		h.Get("If-Modified-Since"),
		h.Get("If-Match"),
		h.Get("If-None-Match"),
		h.Get("If-Unmodified-Since"),
		h.Get("Range"),
	}
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteString(azureCanonicalizedHeaders(h))
	resource := "/" + account + resourcePath
	if len(query) > 0 {
		keys := make([]string, 0, len(query))
		for k := range query {
			keys = append(keys, strings.ToLower(k))
		}
		sort.Strings(keys)
		seen := map[string]bool{}
		// Re-map lowercased keys to original values while preserving order.
		lowerVals := map[string][]string{}
		for k, vals := range query {
			lk := strings.ToLower(k)
			lowerVals[lk] = append(lowerVals[lk], vals...)
		}
		for _, lk := range keys {
			if seen[lk] {
				continue
			}
			seen[lk] = true
			vals := lowerVals[lk]
			sort.Strings(vals)
			resource += "\n" + lk + ":" + strings.Join(vals, ",")
		}
	}
	b.WriteString(resource)
	sig := hmacSHA256(key, b.String())
	return "SharedKey " + account + ":" + base64.StdEncoding.EncodeToString(sig)
}

func readAzureErrorCode(body []byte) string {
	var doc struct {
		Code string `xml:"Code"`
	}
	if xml.Unmarshal(body, &doc) != nil {
		return ""
	}
	return sanitizeS3ProviderCode(doc.Code)
}

func (c *AzureBlobClient) doRequest(ctx context.Context, method string, decodedPath, escapedPath string, query url.Values, isObject bool, operation string, extraHeaders http.Header, validate func(*http.Response) error) (*http.Response, error) {
	maxAttempts := c.cfg.Retry.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr *ObjectStoreError
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, objectCtxErrAsAdapterError(ctx, "Azure Blob")
		}
		if err := c.ensureToken(ctx); err != nil {
			return nil, err
		}
		u := c.buildURL(decodedPath, escapedPath, query)
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, azureConfigError("cannot build Azure Blob request")
		}
		req.URL = u
		req.Header.Set("x-ms-version", azureAPIVersion)
		req.Header.Set("x-ms-date", c.now().UTC().Format(http.TimeFormat))
		req.Header.Set("User-Agent", "sandman-connector/1")
		req.Header.Set("Accept-Encoding", "identity")
		for k, vals := range extraHeaders {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		switch c.cfg.AuthMode {
		case "sharedKey":
			req.Header.Set("Authorization", azureSharedKeySignature(method, req.Header, escapedPath, query, c.cfg.Account, c.sharedKey))
		case "entraServicePrincipal":
			req.Header.Set("Authorization", "Bearer "+c.tokenValue())
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			oe := objectClassifyTransportError(err, "Azure Blob", c.redact("Azure Blob request failed: "+err.Error()))
			lastErr = oe
			if oe.Retryable && attempt < maxAttempts && ctx.Err() == nil {
				if serr := objectSleep(ctx, c.sleep, c.backoff(attempt)); serr != nil {
					return nil, objectCtxErrAsAdapterError(ctx, "Azure Blob")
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
					if errors.As(verr, &oe) {
						oe.Message = c.redact(oe.Message)
						lastErr = oe
						if oe.Retryable && attempt < maxAttempts && ctx.Err() == nil {
							if serr := objectSleep(ctx, c.sleep, c.backoff(attempt)); serr != nil {
								return nil, objectCtxErrAsAdapterError(ctx, "Azure Blob")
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
		providerCode := readAzureErrorCode(body)
		oe := classifyAzureStatus(resp.StatusCode, providerCode, isObject, operation)
		if resp.StatusCode == http.StatusUnauthorized && attempt < maxAttempts && c.cfg.AuthMode == "entraServicePrincipal" {
			c.invalidateToken()
			lastErr = oe
			if serr := objectSleep(ctx, c.sleep, c.backoff(attempt)); serr != nil {
				return nil, objectCtxErrAsAdapterError(ctx, "Azure Blob")
			}
			continue
		}
		oe.Message = c.redact(oe.Message)
		lastErr = oe
		if oe.Retryable && attempt < maxAttempts && ctx.Err() == nil {
			if serr := objectSleep(ctx, c.sleep, c.backoff(attempt)); serr != nil {
				return nil, objectCtxErrAsAdapterError(ctx, "Azure Blob")
			}
			continue
		}
		return nil, oe
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, &ObjectStoreError{Code: "source_unreachable", Message: "Azure Blob request failed", Retryable: true}
}

type azureListResponse struct {
	XMLName    xml.Name `xml:"EnumerationResults"`
	NextMarker string   `xml:"NextMarker"`
	Blobs      struct {
		Blob []struct {
			Name       string `xml:"Name"`
			Properties struct {
				ContentLength int64  `xml:"Content-Length"`
				ETag          string `xml:"Etag"`
				ContentMD5    string `xml:"Content-MD5"`
				BlobType      string `xml:"BlobType"`
			} `xml:"Properties"`
		} `xml:"Blob"`
	} `xml:"Blobs"`
}

// List returns one bounded page of live Azure block blobs under the configured
// prefix using marker pagination. Append/page blobs are rejected explicitly.
func (c *AzureBlobClient) List(ctx context.Context, req ObjectListRequest) (ObjectListPage, error) {
	decoded, escaped := c.requestPath("container", "")
	q := url.Values{}
	q.Set("restype", "container")
	q.Set("comp", "list")
	q.Set("prefix", c.cfg.Prefix)
	maxResults := req.PageSize
	if maxResults <= 0 || maxResults > azureBlobMaxListResults {
		maxResults = azureBlobMaxListResults
	}
	q.Set("maxresults", strconv.Itoa(maxResults))
	if req.Cursor != "" {
		q.Set("marker", req.Cursor)
	}
	resp, err := c.doRequest(ctx, http.MethodGet, decoded, escaped, q, false, "Azure Blob listing", nil, nil)
	if err != nil {
		if req.Cursor != "" {
			var oe *ObjectStoreError
			if errors.As(err, &oe) && oe.StatusCode == http.StatusBadRequest {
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
		return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: "Azure Blob listing response could not be read", Retryable: true}
	}
	var doc azureListResponse
	if err := xml.Unmarshal(body, &doc); err != nil {
		return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: "Azure Blob listing response is not valid XML", Retryable: true}
	}
	page := ObjectListPage{NextCursor: strings.TrimSpace(doc.NextMarker), Items: make([]ObjectListItem, 0, len(doc.Blobs.Blob))}
	for _, b := range doc.Blobs.Blob {
		if b.Properties.BlobType != "" && b.Properties.BlobType != "BlockBlob" {
			return ObjectListPage{}, &ObjectStoreError{Code: "unsupported_blob_type", Message: fmt.Sprintf("Azure blob %q has unsupported type %q; only block blobs are supported", boundedKey(b.Name), sanitizeS3ProviderCode(b.Properties.BlobType)), Retryable: false}
		}
		if b.Properties.ContentLength < 0 {
			return ObjectListPage{}, &ObjectStoreError{Code: "source_inconsistent", Message: fmt.Sprintf("Azure blob %q has a negative size", boundedKey(b.Name)), Retryable: true}
		}
		page.Items = append(page.Items, ObjectListItem{
			Key:      b.Name,
			Size:     b.Properties.ContentLength,
			ETag:     normalizeETag(b.Properties.ETag),
			Checksum: strings.TrimSpace(b.Properties.ContentMD5),
			Type:     b.Properties.BlobType,
		})
	}
	return page, nil
}

type azureObjectReader struct {
	body     io.ReadCloser
	observed ObjectObserved
}

func (r *azureObjectReader) Read(p []byte) (int, error) { return r.body.Read(p) }
func (r *azureObjectReader) Close() error               { return r.body.Close() }
func (r *azureObjectReader) Observed() ObjectObserved   { return r.observed }

// OpenObject streams one block blob with a conditional If-Match on the
// planned ETag when available, and verifies response-side size/ETag hints
// against the planned listing identity.
func (c *AzureBlobClient) OpenObject(ctx context.Context, ref ObjectRef) (ObjectReader, error) {
	decoded, escaped := c.requestPath("blob", ref.Key)
	q := url.Values{}
	headers := http.Header{}
	if ref.ETag != "" {
		headers.Set("If-Match", `"`+ref.ETag+`"`)
	}
	resp, err := c.doRequest(ctx, http.MethodGet, decoded, escaped, q, true, "Azure Blob download", headers, func(resp *http.Response) error {
		if cl := strings.TrimSpace(resp.Header.Get("Content-Length")); cl != "" {
			n, err := strconv.ParseInt(cl, 10, 64)
			if err != nil || n < 0 {
				return &ObjectStoreError{Code: "source_inconsistent", Message: "Azure Blob download returned an invalid Content-Length", Retryable: true}
			}
			if n != ref.Size {
				return &ObjectStoreError{Code: "source_changed", Message: fmt.Sprintf("Azure blob %q size changed while streaming", boundedKey(ref.Key)), Retryable: true}
			}
		}
		if etag := normalizeETag(resp.Header.Get("ETag")); etag != "" && ref.ETag != "" && etag != ref.ETag {
			return &ObjectStoreError{Code: "source_changed", Message: fmt.Sprintf("Azure blob %q ETag changed while streaming", boundedKey(ref.Key)), Retryable: true}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	declared := int64(-1)
	if cl := strings.TrimSpace(resp.Header.Get("Content-Length")); cl != "" {
		if n, err := strconv.ParseInt(cl, 10, 64); err == nil {
			declared = n
		}
	}
	return &azureObjectReader{
		body: resp.Body,
		observed: ObjectObserved{
			DeclaredSize: declared,
			ETag:         normalizeETag(resp.Header.Get("ETag")),
		},
	}, nil
}

func (c *AzureBlobClient) Close() error { return nil }

// Open validates credentials, fetches an Entra token eagerly when configured,
// and returns the provider client.
func (d *AzureBlobDriver) Open(ctx context.Context, cfg ObjectStoreConfig, creds Credentials, opts ObjectClientOptions) (ObjectClient, error) {
	c, err := NewAzureBlobClient(cfg, creds, opts)
	if err != nil {
		return nil, err
	}
	if err := c.ensureToken(ctx); err != nil {
		return nil, err
	}
	return c, nil
}
