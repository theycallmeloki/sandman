package connectors

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"sandman/client"
)

// Cloud object-store source schemas and semantic validation. GCS and Azure
// Blob share the object-store declaration fields (prefix/include/exclude,
// versioning/onDelete, maxObjectBytes, allowInsecureHttp) with the S3 adapter
// but each provider validates its own addressing and auth fields strictly.

var (
	gcsProjectRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	gcsBucketRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*[a-z0-9]$`)
	azureAccountRE   = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	azureContainerRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]$`)
	azureGUIDRE      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

func gcsAuthSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"mode":        scalar(kindString),
		"credentials": secretRefSchema(),
	})
}

func gcsSourceSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":              scalar(kindString),
		"endpoint":          scalar(kindString),
		"project":           scalar(kindString),
		"bucket":            scalar(kindString),
		"prefix":            scalar(kindString),
		"include":           listSchema(scalar(kindString)),
		"exclude":           listSchema(scalar(kindString)),
		"versioning":        scalar(kindString),
		"onDelete":          scalar(kindString),
		"maxObjectBytes":    scalar(kindSize),
		"allowInsecureHttp": scalar(kindBool),
		"auth":              gcsAuthSchema(),
	})
}

func azureBlobAuthSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"mode":         scalar(kindString),
		"tenantId":     scalar(kindString),
		"clientId":     scalar(kindString),
		"clientSecret": secretRefSchema(),
		"sas":          secretRefSchema(),
		"sharedKey":    secretRefSchema(),
	})
}

func azureBlobSourceSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":              scalar(kindString),
		"endpoint":          scalar(kindString),
		"account":           scalar(kindString),
		"container":         scalar(kindString),
		"prefix":            scalar(kindString),
		"include":           listSchema(scalar(kindString)),
		"exclude":           listSchema(scalar(kindString)),
		"versioning":        scalar(kindString),
		"onDelete":          scalar(kindString),
		"maxObjectBytes":    scalar(kindSize),
		"allowInsecureHttp": scalar(kindBool),
		"auth":              azureBlobAuthSchema(),
	})
}

// validateCloudEndpoint checks an optional provider endpoint for scheme,
// userinfo, query/fragment, metadata-host, and plaintext-loopback safety. It
// returns ("", "") for an empty endpoint (provider default) or a valid one.
func validateCloudEndpoint(raw string, allowInsecure bool, label string) (code, msg string) {
	if raw == "" {
		return "", ""
	}
	if len(raw) > maxPathLength {
		return DiagInvalidValue, "endpoint is longer than the allowed limit"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return DiagInvalidValue, fmt.Sprintf("invalid %s endpoint %q", label, raw)
	}
	if u.User != nil {
		return DiagSecretValue, fmt.Sprintf("%s endpoint must not embed credentials in URL userinfo; use secret references", label)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return DiagInvalidValue, fmt.Sprintf("%s endpoint must not include a query string or fragment", label)
	}
	host := u.Hostname()
	if isForbiddenHost(host) {
		return DiagInvalidValue, fmt.Sprintf("%s endpoint host %q is a link-local/cloud metadata address and is refused", label, host)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowInsecure {
			return DiagInvalidValue, fmt.Sprintf("plaintext http %s endpoint requires allowInsecureHttp: true", label)
		}
		if !isLoopbackHost(host) && host != "localhost" {
			return DiagInvalidValue, "allowInsecureHttp permits plaintext HTTP only for loopback endpoints"
		}
	default:
		return DiagInvalidValue, fmt.Sprintf("%s endpoint must use https:// (or explicit loopback http with allowInsecureHttp: true)", label)
	}
	return "", ""
}

func validateGCS(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	if code, msg := validateCloudEndpoint(s.Endpoint, s.AllowInsecureHTTP, "GCS"); code != "" {
		c.add(code, "source.endpoint", 1, msg)
	}
	if s.Project == "" {
		c.add(DiagInvalidConnector, "source.project", 1, "source.project is required")
	} else if len(s.Project) > 128 || !gcsProjectRE.MatchString(s.Project) {
		c.add(DiagInvalidValue, "source.project", 1, fmt.Sprintf("invalid GCS project %q", s.Project))
	}
	if s.Bucket == "" {
		c.add(DiagInvalidConnector, "source.bucket", 1, "source.bucket is required")
	} else if len(s.Bucket) > 222 || len(s.Bucket) < 3 || !gcsBucketRE.MatchString(s.Bucket) || strings.Contains(s.Bucket, "..") {
		c.add(DiagInvalidValue, "source.bucket", 1, fmt.Sprintf("invalid GCS bucket name %q", s.Bucket))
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
	validateObjectOnDeleteAndSize(s, raw, c)
	validateGCSAuth(s, c)
}

func validateAzureBlob(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	if code, msg := validateCloudEndpoint(s.Endpoint, s.AllowInsecureHTTP, "Azure Blob"); code != "" {
		c.add(code, "source.endpoint", 1, msg)
	} else if s.Endpoint != "" {
		if u, err := url.Parse(s.Endpoint); err == nil && strings.Trim(u.Path, "/") != "" {
			c.add(DiagInvalidValue, "source.endpoint", 1, "Azure Blob endpoint must not include a path")
		}
	}
	if s.Account == "" {
		c.add(DiagInvalidConnector, "source.account", 1, "source.account is required")
	} else if !azureAccountRE.MatchString(s.Account) {
		c.add(DiagInvalidValue, "source.account", 1, fmt.Sprintf("invalid Azure storage account %q: expected 3-24 lowercase letters or digits", s.Account))
	}
	if s.Container == "" {
		c.add(DiagInvalidConnector, "source.container", 1, "source.container is required")
	} else if len(s.Container) < 3 || len(s.Container) > 63 || !azureContainerRE.MatchString(s.Container) || strings.Contains(s.Container, "--") {
		c.add(DiagInvalidValue, "source.container", 1, fmt.Sprintf("invalid Azure container name %q", s.Container))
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
			c.add(DiagInvalidValue, "source.versioning", 1, "versioning must be one of auto, disabled")
		} else {
			s.Versioning = "auto"
		}
	}
	switch s.Versioning {
	case "auto", "disabled":
	case "required":
		c.add(DiagInvalidValue, "source.versioning", 1, "Azure Blob driver v1 does not provide immutable version identity; versioning: required is unsupported (use auto or disabled, or the s3 source type for versioned S3-compatible storage)")
	default:
		c.add(DiagInvalidValue, "source.versioning", 1, fmt.Sprintf("invalid versioning mode %q; allowed: auto, disabled", s.Versioning))
	}
	validateObjectOnDeleteAndSize(s, raw, c)
	validateAzureBlobAuth(s, c)
}

func validateObjectOnDeleteAndSize(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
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
}

func rejectUnexpectedCloudAuthFields(a *client.ConnectorSourceAuth, allowed map[string]bool, c *diagCollector) {
	reject := func(field string, set bool) {
		if set && !allowed[field] {
			c.add(DiagInvalidValue, "source.auth."+field, 1, fmt.Sprintf("auth.%s is not valid for auth.mode %q", field, a.Mode))
		}
	}
	reject("type", a.Type != "")
	reject("header", a.Header != "")
	reject("username", a.Username != "")
	reject("token", a.Token != nil)
	reject("password", a.Password != nil)
	reject("credentials", a.Credentials != nil)
	reject("tenantId", a.TenantID != "")
	reject("clientId", a.ClientID != "")
	reject("clientSecret", a.ClientSecret != nil)
	reject("sas", a.SAS != nil)
	reject("sharedKey", a.SharedKey != nil)
}

func validateGCSAuth(s *client.ConnectorSource, c *diagCollector) {
	a := s.Auth
	if a == nil {
		c.add(DiagInvalidConnector, "source.auth", 1, "source.auth is required for gcs sources")
		return
	}
	if a.Mode == "" {
		c.add(DiagInvalidConnector, "source.auth.mode", 1, "source.auth.mode is required (serviceAccount)")
		return
	}
	switch a.Mode {
	case "serviceAccount":
		validateSecretRef(a.Credentials, "source.auth.credentials", true, c)
		rejectUnexpectedCloudAuthFields(a, map[string]bool{"credentials": true}, c)
	case "hmac", "workloadIdentity":
		c.add(DiagInvalidValue, "source.auth.mode", 1, fmt.Sprintf("GCS auth.mode %q is not supported by the native v1 driver; supported: serviceAccount (use source.type: s3 with GCS S3 interoperability endpoint for HMAC keys)", a.Mode))
		rejectUnexpectedCloudAuthFields(a, map[string]bool{}, c)
	default:
		c.add(DiagInvalidValue, "source.auth.mode", 1, fmt.Sprintf("invalid GCS auth.mode %q; allowed: serviceAccount", a.Mode))
		rejectUnexpectedCloudAuthFields(a, map[string]bool{}, c)
	}
}

func validateAzureBlobAuth(s *client.ConnectorSource, c *diagCollector) {
	a := s.Auth
	if a == nil {
		c.add(DiagInvalidConnector, "source.auth", 1, "source.auth is required for azure_blob sources")
		return
	}
	if a.Mode == "" {
		c.add(DiagInvalidConnector, "source.auth.mode", 1, "source.auth.mode is required (sas, sharedKey, or entraServicePrincipal)")
		return
	}
	switch a.Mode {
	case "sas":
		validateSecretRef(a.SAS, "source.auth.sas", true, c)
		rejectUnexpectedCloudAuthFields(a, map[string]bool{"sas": true}, c)
	case "sharedKey":
		validateSecretRef(a.SharedKey, "source.auth.sharedKey", true, c)
		rejectUnexpectedCloudAuthFields(a, map[string]bool{"sharedKey": true}, c)
	case "entraServicePrincipal":
		if a.TenantID == "" {
			c.add(DiagInvalidConnector, "source.auth.tenantId", 1, "source.auth.tenantId is required for auth.mode entraServicePrincipal")
		} else if !azureGUIDRE.MatchString(a.TenantID) {
			c.add(DiagInvalidValue, "source.auth.tenantId", 1, "source.auth.tenantId must be a UUID")
		}
		if a.ClientID == "" {
			c.add(DiagInvalidConnector, "source.auth.clientId", 1, "source.auth.clientId is required for auth.mode entraServicePrincipal")
		} else if !azureGUIDRE.MatchString(a.ClientID) {
			c.add(DiagInvalidValue, "source.auth.clientId", 1, "source.auth.clientId must be a UUID")
		}
		validateSecretRef(a.ClientSecret, "source.auth.clientSecret", true, c)
		rejectUnexpectedCloudAuthFields(a, map[string]bool{"tenantId": true, "clientId": true, "clientSecret": true}, c)
	case "workloadIdentity":
		c.add(DiagInvalidValue, "source.auth.mode", 1, fmt.Sprintf("Azure Blob auth.mode %q is not supported by the native v1 driver; supported: sas, sharedKey, entraServicePrincipal", a.Mode))
		rejectUnexpectedCloudAuthFields(a, map[string]bool{}, c)
	default:
		c.add(DiagInvalidValue, "source.auth.mode", 1, fmt.Sprintf("invalid Azure Blob auth.mode %q; allowed: sas, sharedKey, entraServicePrincipal", a.Mode))
		rejectUnexpectedCloudAuthFields(a, map[string]bool{}, c)
	}
}
