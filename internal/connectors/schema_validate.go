package connectors

// Connector declaration semantic validation: source-specific fields, targets,
// schedules, retry policy, limits, and endpoint safety.

import (
	"fmt"
	"net"
	"net/url"
	pathpkg "path"
	"regexp"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func isSecretValueField(name string) bool {
	switch strings.ToLower(name) {
	case "value", "values", "data", "password", "token", "plaintext", "content",
		"raw", "literal", "secretvalue", "credentials", "credential", "secret",
		"secrets", "secretkey", "secretaccesskey", "accesskeyid", "accesskey",
		"sessiontoken", "sessionkey", "apikey", "privatekey",
		"connectionstring", "bearertoken", "clientsecret", "cacert", "pem",
		"certificate", "kubeconfig", "passwd", "authorization":
		return true
	}
	return false
}

func secretValueMessage(field string) string {
	return fmt.Sprintf("field %q carries a literal credential value; connector declarations must contain secret references only — replace the value with {\"secretRef\": \"<secret-name>\"} and store the value out of band (for example with `sandman secret create`)", field)
}

func validateSemantics(d *client.Connector, raw map[string]any, c *diagCollector) {
	if d.APIVersion != client.ConnectorAPIVersion {
		c.add(DiagInvalidConnector, "apiVersion", 1, fmt.Sprintf("apiVersion must be %q, got %q", client.ConnectorAPIVersion, d.APIVersion))
	}
	if d.Kind != client.ConnectorKind {
		c.add(DiagInvalidConnector, "kind", 1, fmt.Sprintf("kind must be %q, got %q", client.ConnectorKind, d.Kind))
	}
	if d.Name == "" {
		c.add(DiagInvalidConnector, "name", 1, "connector name is required")
	} else if len(d.Name) > maxPathLength || !store.ValidName(d.Name) {
		c.add(DiagInvalidConnector, "name", 1, fmt.Sprintf("invalid connector name %q: names must be non-empty, have no path separators, and not start with a dot", d.Name))
	}
	if len(d.Description) > 4096 {
		c.add(DiagInvalidValue, "description", 1, "description is longer than 4096 bytes")
	}

	// source shared presence checks
	if _, ok := raw["source"].(map[string]any); !ok {
		c.add(DiagInvalidConnector, "source", 1, "source is required")
	}
	sourceRaw, _ := raw["source"].(map[string]any)
	switch d.Source.Type {
	case "":
		// already reported
	case "s3":
		validateS3(&d.Source, sourceRaw, c)
	case "gcs":
		validateGCS(&d.Source, sourceRaw, c)
	case "azure_blob":
		validateAzureBlob(&d.Source, sourceRaw, c)
	case "postgres":
		validatePostgres(&d.Source, sourceRaw, c)
	case "parquet", "arrow":
		validateDataset(&d.Source, sourceRaw, c)
	case "huggingface":
		validateHuggingFace(&d.Source, sourceRaw, c)
	case "http":
		validateHTTP(&d.Source, sourceRaw, c)
	case "kafka":
		validateKafka(&d.Source, sourceRaw, c)
	default:
		c.add(DiagUnsupportedSource, "source.type", 1, fmt.Sprintf("unsupported source type %q; supported types: %s", d.Source.Type, supportedSourceTypes))
	}

	// target
	validateTarget(&d.Target, c)

	// schedule
	if d.Schedule == nil {
		d.Schedule = &client.ConnectorSchedule{Mode: "manual", Timezone: "UTC"}
	}
	validateSchedule(d.Schedule, c)

	// policy
	if d.Policy == nil {
		d.Policy = &client.ConnectorPolicy{}
	}
	validatePolicy(d.Policy, rawHas(raw, "policy", "timeout"), rawHas(raw, "policy", "retry", "maxAttempts"), c)

	// limits
	if d.Limits == nil {
		d.Limits = &client.ConnectorLimits{MaxPages: 10000, MaxObjects: 100000, MaxBytes: 10 << 30}
	}
	validateLimits(d.Limits, raw, c)
}

func rawHas(raw map[string]any, path ...string) bool {
	var cur any = raw
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		v, ok := m[p]
		if !ok {
			return false
		}
		cur = v
	}
	return true
}

func hasField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	_, ok := m[key]
	return ok
}

func validateTarget(t *client.ConnectorTarget, c *diagCollector) {
	if t.Repository == "" {
		c.add(DiagInvalidConnector, "target.repository", 1, "target.repository is required")
	} else if !store.ValidName(t.Repository) || len(t.Repository) > maxPathLength {
		c.add(DiagInvalidConnector, "target.repository", 1, fmt.Sprintf("invalid target repository %q", t.Repository))
	}
	if t.Branch == "" {
		c.add(DiagInvalidConnector, "target.branch", 1, "target.branch is required")
	} else if !store.ValidName(t.Branch) || len(t.Branch) > maxPathLength {
		c.add(DiagInvalidConnector, "target.branch", 1, fmt.Sprintf("invalid target branch %q", t.Branch))
	}
	if t.PathPrefix != "" {
		if err := validateRelativePrefix(t.PathPrefix, false); err != nil {
			c.add(DiagInvalidValue, "target.pathPrefix", 1, err.Error())
		}
	}
	if t.ManifestPath == "" {
		t.ManifestPath = ".sandman/connector-manifest.json"
	}
	if err := validateSafeRelativeFile(t.ManifestPath); err != nil {
		c.add(DiagInvalidValue, "target.manifestPath", 1, err.Error())
	} else if t.PathPrefix != "" && (t.ManifestPath == t.PathPrefix || strings.HasPrefix(t.ManifestPath, t.PathPrefix+"/")) {
		c.add(DiagInvalidValue, "target.manifestPath", 1, "manifestPath must not collide with target.pathPrefix")
	}
}

func validateRelativePrefix(p string, allowTrailingSlash bool) error {
	if len(p) > maxPrefixLength {
		return fmt.Errorf("prefix is %d characters; the limit is %d", len(p), maxPrefixLength)
	}
	if strings.ContainsAny(p, "\\\x00") || strings.Contains(p, "://") {
		return fmt.Errorf("prefix %q must be a safe relative POSIX path without URL schemes or backslashes", p)
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("prefix %q must not start with '/'", p)
	}
	if strings.Contains(p, "//") {
		return fmt.Errorf("prefix %q must not contain empty path components", p)
	}
	trimmed := p
	if allowTrailingSlash {
		trimmed = strings.TrimSuffix(trimmed, "/")
	}
	if trimmed == "" {
		return fmt.Errorf("prefix must not be empty")
	}
	for _, comp := range strings.Split(trimmed, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("prefix %q contains an unsafe path component %q", p, comp)
		}
		if len(comp) > maxPathLength {
			return fmt.Errorf("prefix component is longer than %d characters", maxPathLength)
		}
	}
	return nil
}

func validateSafeRelativeFile(p string) error {
	if len(p) > maxPathLength {
		return fmt.Errorf("path is %d characters; the limit is %d", len(p), maxPathLength)
	}
	if strings.ContainsAny(p, "\\\x00") || strings.Contains(p, "://") {
		return fmt.Errorf("path %q must be a safe relative POSIX path without URL schemes or backslashes", p)
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("path %q must not start with '/'", p)
	}
	cleaned := pathpkg.Clean(p)
	if cleaned != p || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("path %q is not a normalized safe relative path", p)
	}
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("path %q contains an unsafe path component %q", p, comp)
		}
	}
	return nil
}

var (
	identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*(\.[A-Za-z_][A-Za-z0-9_$]*)?$`)
	hostnameRE   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	cronFieldRE  = regexp.MustCompile(`^[0-9*/,\-?]+$`)
)

func validateSecretRef(ref *client.ConnectorSecretRef, path string, required bool, c *diagCollector) {
	if ref == nil {
		if required {
			c.add(DiagInvalidConnector, path, 1, "secret reference is required")
		}
		return
	}
	name := ref.SecretRef
	if strings.TrimSpace(name) == "" {
		c.add(DiagInvalidConnector, path+".secretRef", 1, "secretRef must name an existing daemon secret")
		return
	}
	if !store.ValidName(name) || len(name) > maxPathLength {
		c.add(DiagInvalidConnector, path+".secretRef", 1, fmt.Sprintf("invalid secret name %q", name))
	}
}

func validateOptionalSecretName(name, path string, c *diagCollector) {
	if name == "" {
		return
	}
	if !store.ValidName(name) || len(name) > maxPathLength {
		c.add(DiagInvalidConnector, path, 1, fmt.Sprintf("invalid secret name %q", name))
	}
}

func validateS3(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	if s.Endpoint != "" {
		if len(s.Endpoint) > maxPathLength {
			c.add(DiagInvalidValue, "source.endpoint", 1, "endpoint is longer than the allowed limit")
		}
		u, err := url.Parse(s.Endpoint)
		if err != nil || u.Host == "" {
			c.add(DiagInvalidValue, "source.endpoint", 1, fmt.Sprintf("invalid S3 endpoint %q", s.Endpoint))
		} else {
			if u.User != nil {
				c.add(DiagSecretValue, "source.endpoint", 1, "S3 endpoint must not embed credentials in URL userinfo; use secret references")
			}
			if u.RawQuery != "" || u.Fragment != "" {
				c.add(DiagInvalidValue, "source.endpoint", 1, "S3 endpoint must not include a query string or fragment")
			}
			host := u.Hostname()
			if isForbiddenHost(host) {
				c.add(DiagInvalidValue, "source.endpoint", 1, fmt.Sprintf("S3 endpoint host %q is a link-local/cloud metadata address and is refused", host))
			}
			switch u.Scheme {
			case "https":
			case "http":
				if !s.AllowInsecureHTTP {
					c.add(DiagInvalidValue, "source.endpoint", 1, "plaintext http S3 endpoint requires allowInsecureHttp: true")
				} else if !isLoopbackHost(host) && host != "localhost" {
					c.add(DiagInvalidValue, "source.endpoint", 1, "allowInsecureHttp permits plaintext HTTP only for loopback endpoints")
				}
			default:
				c.add(DiagInvalidValue, "source.endpoint", 1, "S3 endpoint must use https:// (or explicit loopback http with allowInsecureHttp: true)")
			}
		}
	}
	if s.Bucket == "" {
		c.add(DiagInvalidConnector, "source.bucket", 1, "source.bucket is required")
	} else if len(s.Bucket) > maxPathLength || strings.ContainsAny(s.Bucket, `/\`) || s.Bucket == "." || s.Bucket == ".." {
		c.add(DiagInvalidValue, "source.bucket", 1, fmt.Sprintf("invalid bucket name %q", s.Bucket))
	}
	if s.Prefix == "" {
		c.add(DiagInvalidConnector, "source.prefix", 1, "source.prefix is required")
	} else if err := validateRelativePrefix(s.Prefix, true); err != nil {
		c.add(DiagInvalidValue, "source.prefix", 1, err.Error())
	}
	validatePatterns(s.Include, "source.include", c)
	validatePatterns(s.Exclude, "source.exclude", c)
	if s.Versioning == "" {
		if hasField(raw, "versioning") {
			c.add(DiagInvalidValue, "source.versioning", 1, "versioning must be one of auto, required, disabled")
		} else {
			s.Versioning = "auto"
		}
	}
	switch s.Versioning {
	case "auto", "required", "disabled":
	default:
		c.add(DiagInvalidValue, "source.versioning", 1, fmt.Sprintf("invalid versioning mode %q; allowed: auto, required, disabled", s.Versioning))
	}
	if s.OnDelete == "" {
		if hasField(raw, "onDelete") {
			c.add(DiagInvalidValue, "source.onDelete", 1, "onDelete must be one of delete, retain")
		} else {
			s.OnDelete = "delete"
		}
	}
	switch s.OnDelete {
	case "delete", "retain":
	default:
		c.add(DiagInvalidValue, "source.onDelete", 1, fmt.Sprintf("invalid onDelete policy %q; allowed: delete, retain", s.OnDelete))
	}
	if s.MaxObjectBytes == 0 {
		if hasField(raw, "maxObjectBytes") {
			c.add(DiagInvalidValue, "source.maxObjectBytes", 1, "maxObjectBytes must be positive")
		} else {
			s.MaxObjectBytes = 256 << 20
		}
	}
	if s.MaxObjectBytes < 0 || s.MaxObjectBytes > HardMaxBytes {
		c.add(DiagInvalidValue, "source.maxObjectBytes", 1, fmt.Sprintf("maxObjectBytes must be positive and at most %d", int64(HardMaxBytes)))
	}
	if s.Credentials == nil {
		c.add(DiagInvalidConnector, "source.credentials", 1, "source.credentials is required")
	} else {
		validateSecretRef(s.Credentials.AccessKeyID, "source.credentials.accessKeyId", true, c)
		validateSecretRef(s.Credentials.SecretAccessKey, "source.credentials.secretAccessKey", true, c)
		validateSecretRef(s.Credentials.SessionToken, "source.credentials.sessionToken", false, c)
	}
}

var (
	hfRepoComponentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*[A-Za-z0-9]$|^[A-Za-z0-9]$`)
	hfRevisionCompRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	hfCommitSHA1RE    = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

func validateHuggingFaceRepoID(id string) error {
	if id == "" {
		return fmt.Errorf("source.repoId is required")
	}
	if len(id) > 256 {
		return fmt.Errorf("repoId is longer than 256 characters")
	}
	if strings.ContainsAny(id, " \t\r\n\\\x00") || strings.Contains(id, "://") || strings.HasPrefix(id, "/") || strings.HasSuffix(id, "/") {
		return fmt.Errorf("invalid repoId %q", id)
	}
	parts := strings.Split(id, "/")
	if len(parts) < 1 || len(parts) > 2 {
		return fmt.Errorf("repoId %q must be <name> or <namespace>/<name>", id)
	}
	for _, part := range parts {
		if len(part) > 128 || strings.Contains(part, "..") || !hfRepoComponentRE.MatchString(part) {
			return fmt.Errorf("invalid repoId %q", id)
		}
	}
	return nil
}

func validateHuggingFaceRevision(rev string) error {
	if rev == "" {
		return fmt.Errorf("revision is required")
	}
	if len(rev) > 256 {
		return fmt.Errorf("revision is longer than 256 characters")
	}
	if strings.ContainsAny(rev, " \t\r\n\\\x00?#%@:~^*[]") || strings.Contains(rev, "..") || strings.Contains(rev, "//") {
		return fmt.Errorf("invalid revision %q", rev)
	}
	if strings.HasPrefix(rev, "/") || strings.HasSuffix(rev, "/") || strings.HasPrefix(rev, ".") {
		return fmt.Errorf("invalid revision %q", rev)
	}
	for _, part := range strings.Split(rev, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 128 || !hfRevisionCompRE.MatchString(part) {
			return fmt.Errorf("invalid revision %q", rev)
		}
	}
	return nil
}

func validateHuggingFace(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	if s.Endpoint != "" {
		if len(s.Endpoint) > maxPathLength {
			c.add(DiagInvalidValue, "source.endpoint", 1, "endpoint is longer than the allowed limit")
		}
		u, err := url.Parse(s.Endpoint)
		if err != nil || u.Host == "" {
			c.add(DiagInvalidValue, "source.endpoint", 1, fmt.Sprintf("invalid Hugging Face endpoint %q", s.Endpoint))
		} else {
			if u.User != nil {
				c.add(DiagSecretValue, "source.endpoint", 1, "Hugging Face endpoint must not embed credentials in URL userinfo; use secret references")
			}
			if u.RawQuery != "" || u.Fragment != "" {
				c.add(DiagInvalidValue, "source.endpoint", 1, "Hugging Face endpoint must not include a query string or fragment")
			}
			host := u.Hostname()
			if isForbiddenHost(host) {
				c.add(DiagInvalidValue, "source.endpoint", 1, fmt.Sprintf("Hugging Face endpoint host %q is a link-local/cloud metadata address and is refused", host))
			}
			switch u.Scheme {
			case "https":
			case "http":
				if !s.AllowInsecureHTTP {
					c.add(DiagInvalidValue, "source.endpoint", 1, "plaintext http Hugging Face endpoint requires allowInsecureHttp: true")
				} else if !isLoopbackHost(host) && host != "localhost" {
					c.add(DiagInvalidValue, "source.endpoint", 1, "allowInsecureHttp permits plaintext HTTP only for loopback endpoints")
				}
			default:
				c.add(DiagInvalidValue, "source.endpoint", 1, "Hugging Face endpoint must use https:// (or explicit loopback http with allowInsecureHttp: true)")
			}
		}
	}
	if s.RepoType == "" {
		c.add(DiagInvalidConnector, "source.repoType", 1, "source.repoType is required (dataset or model)")
	} else if s.RepoType != "dataset" && s.RepoType != "model" {
		c.add(DiagInvalidValue, "source.repoType", 1, fmt.Sprintf("invalid repoType %q; allowed: dataset, model", s.RepoType))
	}
	if err := validateHuggingFaceRepoID(s.RepoID); err != nil {
		code := DiagInvalidConnector
		if s.RepoID != "" {
			code = DiagInvalidValue
		}
		c.add(code, "source.repoId", 1, err.Error())
	}
	if s.Revision == "" {
		if hasField(raw, "revision") {
			c.add(DiagInvalidValue, "source.revision", 1, "revision must be a non-empty branch, tag, or commit SHA")
		} else {
			s.Revision = "main"
		}
	} else if err := validateHuggingFaceRevision(s.Revision); err != nil {
		c.add(DiagInvalidValue, "source.revision", 1, err.Error())
	}
	if s.Prefix != "" {
		if err := validateRelativePrefix(s.Prefix, true); err != nil {
			c.add(DiagInvalidValue, "source.prefix", 1, err.Error())
		}
	}
	validatePatterns(s.Include, "source.include", c)
	validatePatterns(s.Exclude, "source.exclude", c)
	if s.MaxObjectBytes == 0 {
		if hasField(raw, "maxObjectBytes") {
			c.add(DiagInvalidValue, "source.maxObjectBytes", 1, "maxObjectBytes must be positive")
		} else {
			s.MaxObjectBytes = 256 << 20
		}
	}
	if s.MaxObjectBytes < 0 || s.MaxObjectBytes > HardMaxBytes {
		c.add(DiagInvalidValue, "source.maxObjectBytes", 1, fmt.Sprintf("maxObjectBytes must be positive and at most %d", int64(HardMaxBytes)))
	}
	validateSecretRef(s.Token, "source.token", false, c)
}

func validateHTTP(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	if s.URL == "" {
		c.add(DiagInvalidConnector, "source.url", 1, "source.url is required")
	} else if code, msg := validateHTTPURL(s.URL, s.AllowInsecureHTTP); code != "" {
		c.add(code, "source.url", 1, msg)
	}
	if s.Method == "" {
		if hasField(raw, "method") {
			c.add(DiagInvalidValue, "source.method", 1, "method must be GET or POST")
		} else {
			s.Method = "GET"
		}
	}
	if s.Method != "GET" && s.Method != "POST" {
		c.add(DiagInvalidValue, "source.method", 1, fmt.Sprintf("invalid HTTP method %q; allowed: GET, POST", s.Method))
	}
	if len(s.Headers) > maxHTTPHeaderCount {
		c.add(DiagInvalidValue, "source.headers", 1, fmt.Sprintf("at most %d headers are allowed, got %d", maxHTTPHeaderCount, len(s.Headers)))
	}
	if len(s.Headers) > 0 {
		for _, name := range sortedStringKeys(s.Headers) {
			value := s.Headers[name]
			if code, msg := validateHTTPStaticHeader(name, value); code != "" {
				c.add(code, "source.headers."+name, 1, msg)
			}
		}
	}
	if s.RequestTimeout == "" {
		if hasField(raw, "requestTimeout") {
			c.add(DiagInvalidValue, "source.requestTimeout", 1, "requestTimeout must be a positive duration at most 24h")
		} else {
			s.RequestTimeout = "30s"
		}
	}
	if d, err := time.ParseDuration(s.RequestTimeout); err != nil || d <= 0 || d > maxRunTimeout {
		c.add(DiagInvalidValue, "source.requestTimeout", 1, fmt.Sprintf("requestTimeout %q must be positive and at most 24h", s.RequestTimeout))
	}
	if s.MaxResponseBytes == 0 {
		if hasField(raw, "maxResponseBytes") {
			c.add(DiagInvalidValue, "source.maxResponseBytes", 1, "maxResponseBytes must be positive")
		} else {
			s.MaxResponseBytes = defaultHTTPMaxResponseBytes
		}
	}
	if s.MaxResponseBytes < 0 || s.MaxResponseBytes > HardMaxBytes {
		c.add(DiagInvalidValue, "source.maxResponseBytes", 1, fmt.Sprintf("maxResponseBytes must be positive and at most %d", int64(HardMaxBytes)))
	}
	validateHTTPAuth(s.Auth, c)
	validateHTTPPagination(s.Pagination, c)
	validateHTTPMapping(s.Mapping, c)
	validateHTTPIncremental(s.Incremental, s.Pagination, c)
}

func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func validateHTTPAuth(a *client.ConnectorHTTPAuth, c *diagCollector) {
	if a == nil {
		return
	}
	if a.Type == "" {
		c.add(DiagInvalidConnector, "source.auth.type", 1, "auth.type is required when auth is declared (bearer, basic, header, or none)")
		return
	}
	switch a.Type {
	case "none":
		if a.Header != "" || a.Username != "" || a.Token != nil || a.Password != nil {
			c.add(DiagInvalidValue, "source.auth.type", 1, "auth.type=none must not declare auth header, username, token, or password")
		}
	case "bearer":
		validateSecretRef(a.Token, "source.auth.token", true, c)
		if a.Header != "" {
			c.add(DiagInvalidValue, "source.auth.header", 1, "auth.header is only valid for auth.type=header")
		}
		if a.Username != "" {
			c.add(DiagInvalidValue, "source.auth.username", 1, "auth.username is only valid for auth.type=basic")
		}
		if a.Password != nil {
			c.add(DiagInvalidValue, "source.auth.password", 1, "auth.password is only valid for auth.type=basic")
		}
	case "basic":
		if a.Username == "" {
			c.add(DiagInvalidConnector, "source.auth.username", 1, "auth.username is required for auth.type=basic")
		} else if len(a.Username) > 256 || strings.ContainsAny(a.Username, "\r\n\x00") {
			c.add(DiagInvalidValue, "source.auth.username", 1, "auth.username must be at most 256 characters without control characters")
		}
		validateSecretRef(a.Password, "source.auth.password", true, c)
		if a.Header != "" {
			c.add(DiagInvalidValue, "source.auth.header", 1, "auth.header is only valid for auth.type=header")
		}
		if a.Token != nil {
			c.add(DiagInvalidValue, "source.auth.token", 1, "auth.token is only valid for auth.type=bearer or header")
		}
	case "header":
		if code, msg := validateHTTPAuthHeaderName(a.Header); code != "" {
			c.add(code, "source.auth.header", 1, msg)
		}
		validateSecretRef(a.Token, "source.auth.token", true, c)
		if a.Username != "" {
			c.add(DiagInvalidValue, "source.auth.username", 1, "auth.username is only valid for auth.type=basic")
		}
		if a.Password != nil {
			c.add(DiagInvalidValue, "source.auth.password", 1, "auth.password is only valid for auth.type=basic")
		}
	default:
		c.add(DiagInvalidValue, "source.auth.type", 1, fmt.Sprintf("invalid auth.type %q; allowed: bearer, basic, header, none", a.Type))
	}
}

func validateHTTPParamName(name, path string, c *diagCollector) {
	if code, msg := validateHTTPQueryParamName(name); code != "" {
		c.add(code, path, 1, msg)
	}
}

func validateHTTPPagination(p *client.ConnectorHTTPPagination, c *diagCollector) {
	if p == nil {
		return
	}
	if p.Mode == "" {
		p.Mode = "none"
	}
	switch p.Mode {
	case "none", "page", "cursor", "link":
	default:
		c.add(DiagInvalidValue, "source.pagination.mode", 1, fmt.Sprintf("invalid pagination mode %q; allowed: none, page, cursor, link", p.Mode))
	}
	if p.PageParam == "" {
		p.PageParam = "page"
	} else {
		validateHTTPParamName(p.PageParam, "source.pagination.pageParam", c)
	}
	if p.CursorParam == "" {
		p.CursorParam = "cursor"
	} else {
		validateHTTPParamName(p.CursorParam, "source.pagination.cursorParam", c)
	}
	if p.SizeParam != "" {
		validateHTTPParamName(p.SizeParam, "source.pagination.sizeParam", c)
	}
	if p.PageSize == 0 {
		p.PageSize = 100
	}
	if p.PageSize < 1 || p.PageSize > HardMaxObjects {
		c.add(DiagInvalidValue, "source.pagination.pageSize", 1, fmt.Sprintf("pageSize must be between 1 and %d", HardMaxObjects))
	}
	if p.StartPage == 0 {
		p.StartPage = 1
	}
	if p.StartPage < 1 || p.StartPage > HardMaxPages {
		c.add(DiagInvalidValue, "source.pagination.startPage", 1, fmt.Sprintf("startPage must be between 1 and %d", HardMaxPages))
	}
	if p.NextPath != "" {
		if err := validateJSONPath(p.NextPath); err != nil {
			c.add(DiagInvalidValue, "source.pagination.nextPath", 1, err.Error())
		}
	}
	switch p.Mode {
	case "cursor":
		if p.NextPath == "" {
			c.add(DiagInvalidConnector, "source.pagination.nextPath", 1, "pagination mode cursor requires nextPath")
		}
	case "page":
		if p.SizeParam == "" {
			p.SizeParam = "limit"
		}
	}
}

func validateHTTPMapping(m *client.ConnectorHTTPMapping, c *diagCollector) {
	if m == nil {
		return
	}
	if m.ItemsPath != "" {
		if err := validateJSONPath(m.ItemsPath); err != nil {
			c.add(DiagInvalidValue, "source.mapping.itemsPath", 1, err.Error())
		}
	}
	if m.IDPath == "" {
		m.IDPath = "id"
	} else if err := validateJSONPath(m.IDPath); err != nil {
		c.add(DiagInvalidValue, "source.mapping.idPath", 1, err.Error())
	}
	if m.DeletedPath != "" {
		if err := validateJSONPath(m.DeletedPath); err != nil {
			c.add(DiagInvalidValue, "source.mapping.deletedPath", 1, err.Error())
		}
	}
	if len(m.Fields) > 64 {
		c.add(DiagInvalidValue, "source.mapping.fields", 1, fmt.Sprintf("at most 64 mapped fields are allowed, got %d", len(m.Fields)))
	}
	for _, field := range sortedStringKeys(m.Fields) {
		path := "source.mapping.fields." + field
		if code, msg := validateHTTPMappedFieldName(field); code != "" {
			c.add(code, path, 1, msg)
			continue
		}
		if err := validateJSONPath(m.Fields[field]); err != nil {
			c.add(DiagInvalidValue, path, 1, err.Error())
		}
	}
}

func validateHTTPIncremental(in *client.ConnectorHTTPIncremental, p *client.ConnectorHTTPPagination, c *diagCollector) {
	if in == nil {
		return
	}
	if in.CursorPath == "" {
		if in.CursorParam != "" || in.InitialCursor != "" {
			c.add(DiagInvalidConnector, "source.incremental.cursorPath", 1, "incremental.cursorPath is required when cursorParam or initialCursor is set")
		}
		return
	}
	if err := validateJSONPath(in.CursorPath); err != nil {
		c.add(DiagInvalidValue, "source.incremental.cursorPath", 1, err.Error())
	}
	if in.CursorParam == "" {
		in.CursorParam = "since"
	} else {
		validateHTTPParamName(in.CursorParam, "source.incremental.cursorParam", c)
	}
	if len(in.InitialCursor) > 512 || strings.ContainsAny(in.InitialCursor, "\r\n\x00") {
		c.add(DiagInvalidValue, "source.incremental.initialCursor", 1, "initialCursor must be at most 512 characters without control characters")
	}
	if p != nil && in.CursorParam != "" {
		switch {
		case p.Mode == "cursor" && p.CursorParam == in.CursorParam:
			c.add(DiagInvalidValue, "source.incremental.cursorParam", 1, "incremental.cursorParam must differ from pagination.cursorParam")
		case p.Mode == "page" && p.PageParam == in.CursorParam:
			c.add(DiagInvalidValue, "source.incremental.cursorParam", 1, "incremental.cursorParam must differ from pagination.pageParam")
		}
		if p.SizeParam != "" && p.SizeParam == in.CursorParam {
			c.add(DiagInvalidValue, "source.incremental.cursorParam", 1, "incremental.cursorParam must differ from pagination.sizeParam")
		}
	}
}

func validatePatterns(patterns []string, path string, c *diagCollector) {
	if len(patterns) > maxPatterns {
		c.add(DiagInvalidValue, path, 1, fmt.Sprintf("at most %d patterns are allowed, got %d", maxPatterns, len(patterns)))
	}
	for i, p := range patterns {
		pp := fmt.Sprintf("%s[%d]", path, i)
		if p == "" || len(p) > maxPatternLength {
			c.add(DiagInvalidValue, pp, 1, "pattern must be non-empty and at most 512 characters")
			continue
		}
		if strings.ContainsAny(p, `/\`) || strings.Contains(p, "..") {
			c.add(DiagInvalidValue, pp, 1, fmt.Sprintf("pattern %q must match a single path component (no slashes or '..')", p))
			continue
		}
		if _, err := pathpkg.Match(p, "x"); err != nil {
			c.add(DiagInvalidValue, pp, 1, fmt.Sprintf("invalid path glob %q: %v", p, err))
		}
	}
}

func validateDataset(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	if s.Path == "" {
		c.add(DiagInvalidConnector, "source.path", 1, "source.path is required")
	} else if len(s.Path) > maxSourcePathLength || strings.ContainsAny(s.Path, "\x00\r\n") || strings.Contains(s.Path, "://") {
		c.add(DiagInvalidValue, "source.path", 1, fmt.Sprintf("invalid dataset path %q: use a local file or directory path without URL schemes or control characters", s.Path))
	}
	if s.Format == "" {
		if hasField(raw, "format") {
			c.add(DiagInvalidValue, "source.format", 1, "format must be one of auto, parquet, arrow")
		} else if s.Type == "arrow" {
			s.Format = "arrow"
		} else {
			s.Format = "parquet"
		}
	}
	switch s.Format {
	case "auto", "parquet", "arrow":
	default:
		c.add(DiagInvalidValue, "source.format", 1, fmt.Sprintf("invalid dataset format %q; allowed: auto, parquet, arrow", s.Format))
	}
	if s.BatchRows == 0 {
		if hasField(raw, "batchRows") {
			c.add(DiagInvalidValue, "source.batchRows", 1, "batchRows must be positive")
		} else {
			s.BatchRows = 1024
		}
	}
	if s.BatchRows < 1 || s.BatchRows > HardMaxObjects {
		c.add(DiagInvalidValue, "source.batchRows", 1, fmt.Sprintf("batchRows must be between 1 and %d", HardMaxObjects))
	}
	validatePatterns(s.Include, "source.include", c)
	validatePatterns(s.Exclude, "source.exclude", c)
}

func validatePostgres(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	if s.Host == "" {
		c.add(DiagInvalidConnector, "source.host", 1, "source.host is required")
	} else if len(s.Host) > maxPathLength || strings.ContainsAny(s.Host, " \t\r\n/\\@") {
		c.add(DiagInvalidValue, "source.host", 1, fmt.Sprintf("invalid host %q", s.Host))
	} else if isForbiddenHost(s.Host) {
		c.add(DiagInvalidValue, "source.host", 1, fmt.Sprintf("host %q is a link-local/cloud metadata address and is refused", s.Host))
	} else if net.ParseIP(s.Host) == nil && !hostnameRE.MatchString(s.Host) {
		c.add(DiagInvalidValue, "source.host", 1, fmt.Sprintf("invalid host %q", s.Host))
	}
	if s.Port == 0 {
		if hasField(raw, "port") {
			c.add(DiagInvalidValue, "source.port", 1, "port must be between 1 and 65535")
		} else {
			s.Port = 5432
		}
	}
	if s.Port < 1 || s.Port > 65535 {
		c.add(DiagInvalidValue, "source.port", 1, fmt.Sprintf("port %d is outside 1..65535", s.Port))
	}
	if s.Database == "" {
		c.add(DiagInvalidConnector, "source.database", 1, "source.database is required")
	} else if len(s.Database) > maxPathLength || strings.ContainsAny(s.Database, "\x00\r\n") {
		c.add(DiagInvalidValue, "source.database", 1, "invalid database name")
	}
	if s.SSLMode == "" {
		if hasField(raw, "sslMode") {
			c.add(DiagInvalidValue, "source.sslMode", 1, "sslMode must be one of disable, require, verify-ca, verify-full")
		} else {
			s.SSLMode = "require"
		}
	}
	switch s.SSLMode {
	case "disable":
		if !isLoopbackHost(s.Host) && s.Host != "localhost" {
			c.add(DiagInvalidValue, "source.sslMode", 1, "sslMode: disable is permitted only for loopback hosts")
		}
	case "require", "verify-ca", "verify-full":
	default:
		c.add(DiagInvalidValue, "source.sslMode", 1, fmt.Sprintf("invalid sslMode %q; allowed: disable, require, verify-ca, verify-full", s.SSLMode))
	}
	if s.Username == "" {
		c.add(DiagInvalidConnector, "source.username", 1, "source.username is required")
	} else if len(s.Username) > maxPathLength || strings.ContainsAny(s.Username, "\x00\r\n") {
		c.add(DiagInvalidValue, "source.username", 1, "invalid username")
	}
	validateOptionalSecretName(s.CACertSecretRef, "source.caCertSecretRef", c)
	validateSecretRef(s.Password, "source.password", true, c)
	if s.Extraction == nil {
		c.add(DiagInvalidConnector, "source.extraction", 1, "source.extraction is required")
		return
	}
	e := s.Extraction
	extRaw, _ := raw["extraction"].(map[string]any)
	if e.Mode == "" {
		if hasField(extRaw, "mode") {
			c.add(DiagInvalidValue, "source.extraction.mode", 1, "mode must be cursor or full")
		} else {
			e.Mode = "cursor"
		}
	}
	switch e.Mode {
	case "cursor", "full":
	default:
		c.add(DiagInvalidValue, "source.extraction.mode", 1, fmt.Sprintf("invalid extraction mode %q; allowed: cursor, full", e.Mode))
	}
	q := strings.TrimSpace(e.Query)
	e.Query = q
	if q == "" {
		c.add(DiagInvalidConnector, "source.extraction.query", 1, "extraction query is required")
	} else if len(q) > maxQueryBytes {
		c.add(DiagInvalidValue, "source.extraction.query", 1, fmt.Sprintf("query is %d bytes; the limit is %d", len(q), maxQueryBytes))
	} else {
		upper := strings.ToUpper(q)
		if !strings.HasPrefix(upper, "SELECT ") && !strings.HasPrefix(upper, "SELECT\t") && !strings.HasPrefix(upper, "SELECT\n") && !strings.HasPrefix(upper, "WITH ") && !strings.HasPrefix(upper, "WITH\t") && !strings.HasPrefix(upper, "WITH\n") {
			c.add(DiagInvalidValue, "source.extraction.query", 1, "query must be a single read-only SELECT or WITH statement")
		}
		trimmed := strings.TrimSpace(strings.TrimSuffix(q, ";"))
		if strings.Contains(trimmed, ";") {
			c.add(DiagInvalidValue, "source.extraction.query", 1, "query must be a single statement (semicolons/multiple statements are rejected)")
		}
	}
	validateIdentList(e.OrderBy, "source.extraction.orderBy", 1, 4, true, c)
	if e.Mode == "cursor" {
		validateIdentList(e.PrimaryKey, "source.extraction.primaryKey", 1, 32, true, c)
	} else {
		validateIdentList(e.PrimaryKey, "source.extraction.primaryKey", 0, 32, false, c)
	}
	validateSelectedColumns(q, e.OrderBy, "source.extraction.orderBy", c)
	validateSelectedColumns(q, e.PrimaryKey, "source.extraction.primaryKey", c)
	// overlap: optional, 0 allowed, bounded by 24h
	if e.Overlap == "" {
		if hasField(extRaw, "overlap") {
			c.add(DiagInvalidValue, "source.extraction.overlap", 1, "overlap must be a duration between 0s and 24h")
		} else {
			e.Overlap = "0s"
		}
	}
	if d, err := time.ParseDuration(e.Overlap); err != nil || d < 0 || d > maxOverlap {
		c.add(DiagInvalidValue, "source.extraction.overlap", 1, fmt.Sprintf("overlap %q must be between 0s and 24h", e.Overlap))
	}
	if e.PageSize == 0 {
		if hasField(extRaw, "pageSize") {
			c.add(DiagInvalidValue, "source.extraction.pageSize", 1, "pageSize must be positive")
		} else {
			e.PageSize = 1000
		}
	}
	if e.PageSize < 1 || e.PageSize > HardMaxObjects {
		c.add(DiagInvalidValue, "source.extraction.pageSize", 1, fmt.Sprintf("pageSize must be between 1 and %d", HardMaxObjects))
	}
	if e.MaxRowsPerCommit == 0 {
		if hasField(extRaw, "maxRowsPerCommit") {
			c.add(DiagInvalidValue, "source.extraction.maxRowsPerCommit", 1, "maxRowsPerCommit must be positive")
		} else {
			e.MaxRowsPerCommit = 10000
		}
	}
	if e.MaxRowsPerCommit < 1 || e.MaxRowsPerCommit > HardMaxObjects {
		c.add(DiagInvalidValue, "source.extraction.maxRowsPerCommit", 1, fmt.Sprintf("maxRowsPerCommit must be between 1 and %d", HardMaxObjects))
	}
	if e.MaxBytesPerCommit == 0 {
		if hasField(extRaw, "maxBytesPerCommit") {
			c.add(DiagInvalidValue, "source.extraction.maxBytesPerCommit", 1, "maxBytesPerCommit must be positive")
		} else {
			e.MaxBytesPerCommit = 64 << 20
		}
	}
	if e.MaxBytesPerCommit < 1 || e.MaxBytesPerCommit > HardMaxBytes {
		c.add(DiagInvalidValue, "source.extraction.maxBytesPerCommit", 1, fmt.Sprintf("maxBytesPerCommit must be between 1 and %d", int64(HardMaxBytes)))
	}
	if e.OutputFormat == "" {
		if hasField(extRaw, "outputFormat") {
			c.add(DiagInvalidValue, "source.extraction.outputFormat", 1, "outputFormat must be \"ndjson\" in v1")
		} else {
			e.OutputFormat = "ndjson"
		}
	}
	if e.OutputFormat != "ndjson" {
		c.add(DiagInvalidValue, "source.extraction.outputFormat", 1, fmt.Sprintf("outputFormat must be \"ndjson\" in v1, got %q", e.OutputFormat))
	}
}

func validateIdentList(list []string, path string, min, max int, required bool, c *diagCollector) {
	if len(list) == 0 {
		if required {
			c.add(DiagInvalidConnector, path, 1, path+" requires at least one column name")
		}
		return
	}
	if len(list) < min || len(list) > max {
		c.add(DiagInvalidValue, path, 1, fmt.Sprintf("%s must contain between %d and %d column names", path, min, max))
	}
	seen := map[string]bool{}
	for i, col := range list {
		pp := fmt.Sprintf("%s[%d]", path, i)
		if !identifierRE.MatchString(col) {
			c.add(DiagInvalidValue, pp, 1, fmt.Sprintf("invalid column identifier %q", col))
			continue
		}
		key := strings.ToLower(col)
		if seen[key] {
			c.add(DiagInvalidValue, pp, 1, fmt.Sprintf("duplicate column %q", col))
		}
		seen[key] = true
	}
}

func validateSelectedColumns(query string, cols []string, path string, c *diagCollector) {
	if query == "" || len(cols) == 0 {
		return
	}
	for i, col := range cols {
		if !identifierRE.MatchString(col) {
			continue // already diagnosed by validateIdentList
		}
		base := col
		if j := strings.LastIndex(col, "."); j >= 0 {
			base = col[j+1:]
		}
		pat := regexp.MustCompile(`(?i)(^|[^a-z0-9_$])` + regexp.QuoteMeta(base) + `([^a-z0-9_$]|$)`)
		if !pat.MatchString(query) {
			c.add(DiagInvalidValue, fmt.Sprintf("%s[%d]", path, i), 1, fmt.Sprintf("column %q is not present in the extraction query", col))
		}
	}
}

func validateSchedule(s *client.ConnectorSchedule, c *diagCollector) {
	if s.Mode == "" {
		s.Mode = "manual"
	}
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	if s.Timezone != "UTC" {
		c.add(DiagInvalidValue, "schedule.timezone", 1, fmt.Sprintf("schedule.timezone must be UTC, got %q", s.Timezone))
	}
	var period time.Duration
	switch s.Mode {
	case "manual":
		if s.Interval != "" || s.Cron != "" {
			c.add(DiagInvalidValue, "schedule.mode", 1, "manual schedules must not declare interval or cron")
		}
	case "interval":
		if s.Interval == "" {
			c.add(DiagInvalidConnector, "schedule.interval", 1, "interval schedule requires schedule.interval")
		} else if d, err := time.ParseDuration(s.Interval); err != nil {
			c.add(DiagInvalidValue, "schedule.interval", 1, fmt.Sprintf("invalid interval %q: %v", s.Interval, err))
		} else if d < minSchedulePeriod || d > maxSchedulePeriod {
			c.add(DiagInvalidValue, "schedule.interval", 1, fmt.Sprintf("interval %q must be between 1m and 30d", s.Interval))
		} else {
			period = d
		}
		if s.Cron != "" {
			c.add(DiagInvalidValue, "schedule.cron", 1, "interval schedule must not also declare cron")
		}
	case "cron":
		if strings.TrimSpace(s.Cron) == "" {
			c.add(DiagInvalidConnector, "schedule.cron", 1, "cron schedule requires schedule.cron")
		} else if d, err := validateCronExpr(s.Cron); err != nil {
			c.add(DiagInvalidValue, "schedule.cron", 1, err.Error())
		} else {
			period = d
		}
		if s.Interval != "" {
			c.add(DiagInvalidValue, "schedule.interval", 1, "cron schedule must not also declare interval")
		}
	default:
		c.add(DiagInvalidValue, "schedule.mode", 1, fmt.Sprintf("invalid schedule mode %q; allowed: manual, interval, cron", s.Mode))
	}
	if s.Jitter != "" {
		d, err := time.ParseDuration(s.Jitter)
		if err != nil || d < 0 {
			c.add(DiagInvalidValue, "schedule.jitter", 1, fmt.Sprintf("invalid jitter %q", s.Jitter))
		} else {
			limit := 60 * time.Second
			if period > 0 && period < limit {
				limit = period
			}
			if d > limit {
				c.add(DiagInvalidValue, "schedule.jitter", 1, fmt.Sprintf("jitter %q exceeds min(interval, 60s)", s.Jitter))
			}
		}
	}
}

func validateCronExpr(expr string) (time.Duration, error) {
	s := strings.TrimSpace(expr)
	if strings.HasPrefix(s, "@every ") {
		d, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(s, "@every ")))
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("invalid @every cron schedule %q", expr)
		}
		if d < minSchedulePeriod {
			return 0, fmt.Errorf("cron effective period %s is below the 1m minimum", d)
		}
		return d, nil
	}
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return 0, fmt.Errorf("invalid cron schedule %q: expected \"@every <duration>\" or five UTC cron fields", expr)
	}
	for i, f := range fields {
		if !cronFieldRE.MatchString(f) {
			return 0, fmt.Errorf("invalid cron field %d %q", i+1, f)
		}
	}
	return time.Minute, nil
}

func validatePolicy(p *client.ConnectorPolicy, timeoutSet, maxAttemptsSet bool, c *diagCollector) {
	if p.Timeout == "" {
		p.Timeout = "30m"
	}
	if d, err := time.ParseDuration(p.Timeout); err != nil || d <= 0 || d > maxRunTimeout {
		c.add(DiagInvalidValue, "policy.timeout", 1, fmt.Sprintf("timeout %q must be positive and at most 24h", p.Timeout))
	}
	if p.Retry.MaxAttempts == 0 {
		if maxAttemptsSet {
			c.add(DiagInvalidValue, "policy.retry.maxAttempts", 1, "maxAttempts must be between 1 and 10")
		} else {
			p.Retry.MaxAttempts = 1
		}
	}
	if p.Retry.MaxAttempts < 1 || p.Retry.MaxAttempts > 10 {
		c.add(DiagInvalidValue, "policy.retry.maxAttempts", 1, fmt.Sprintf("maxAttempts must be between 1 and 10, got %d", p.Retry.MaxAttempts))
	}
	if p.Retry.InitialBackoff == "" {
		p.Retry.InitialBackoff = "1s"
	}
	if p.Retry.MaxBackoff == "" {
		p.Retry.MaxBackoff = "1m"
	}
	initD, initErr := time.ParseDuration(p.Retry.InitialBackoff)
	maxD, maxErr := time.ParseDuration(p.Retry.MaxBackoff)
	if initErr != nil || initD <= 0 {
		c.add(DiagInvalidValue, "policy.retry.initialBackoff", 1, fmt.Sprintf("initialBackoff %q must be positive", p.Retry.InitialBackoff))
	}
	if maxErr != nil || maxD <= 0 {
		c.add(DiagInvalidValue, "policy.retry.maxBackoff", 1, fmt.Sprintf("maxBackoff %q must be positive", p.Retry.MaxBackoff))
	}
	if initErr == nil && maxErr == nil && initD > maxD {
		c.add(DiagInvalidValue, "policy.retry.initialBackoff", 1, "initialBackoff must be <= maxBackoff")
	}
	if p.Retry.MaxBackoff != "" {
		if d, err := time.ParseDuration(p.Retry.MaxBackoff); err == nil && d > maxRunTimeout {
			c.add(DiagInvalidValue, "policy.retry.maxBackoff", 1, "maxBackoff must be at most 24h")
		}
	}
	if p.PauseAfterConsecutiveFailures < 0 || p.PauseAfterConsecutiveFailures > 100 {
		c.add(DiagInvalidValue, "policy.pauseAfterConsecutiveFailures", 1, "pauseAfterConsecutiveFailures must be between 0 and 100")
	}
}

func validateLimits(l *client.ConnectorLimits, raw map[string]any, c *diagCollector) {
	limitsRaw, _ := raw["limits"].(map[string]any)
	if l.MaxPages == 0 {
		if hasField(limitsRaw, "maxPages") {
			c.add(DiagInvalidValue, "limits.maxPages", 1, "maxPages must be positive")
		} else {
			l.MaxPages = 10000
		}
	}
	if l.MaxPages < 0 || l.MaxPages > HardMaxPages {
		c.add(DiagInvalidValue, "limits.maxPages", 1, fmt.Sprintf("maxPages must be between 1 and %d", HardMaxPages))
	}
	if l.MaxObjects == 0 {
		if hasField(limitsRaw, "maxObjects") {
			c.add(DiagInvalidValue, "limits.maxObjects", 1, "maxObjects must be positive")
		} else {
			l.MaxObjects = 100000
		}
	}
	if l.MaxObjects < 0 || l.MaxObjects > HardMaxObjects {
		c.add(DiagInvalidValue, "limits.maxObjects", 1, fmt.Sprintf("maxObjects must be between 1 and %d", HardMaxObjects))
	}
	if l.MaxBytes == 0 {
		if hasField(limitsRaw, "maxBytes") {
			c.add(DiagInvalidValue, "limits.maxBytes", 1, "maxBytes must be positive")
		} else {
			l.MaxBytes = 10 << 30
		}
	}
	if l.MaxBytes < 0 || l.MaxBytes > HardMaxBytes {
		c.add(DiagInvalidValue, "limits.maxBytes", 1, fmt.Sprintf("maxBytes must be between 1 and %d", int64(HardMaxBytes)))
	}
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func isForbiddenHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if h == "" {
		return false
	}
	switch h {
	case "metadata.google.internal", "metadata.goog", "instance-data", "instance-data.ec2.internal":
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	// AWS/GCP/Azure metadata endpoints live in 169.254.0.0/16 (covered by
	// IsLinkLocalUnicast) and fd00:ec2::254.
	if strings.HasPrefix(strings.ToLower(ip.String()), "fd00:ec2::") {
		return true
	}
	return false
}

// DiagnosticsError converts a failed validation report into an API error
// message carrying the first stable diagnostic code.
