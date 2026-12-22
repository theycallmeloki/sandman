package connectors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	pathpkg "path"
	"strings"
	"time"

	"sandman/client"
)

// Shared cloud object-store abstraction.
//
// Provider drivers (gcs, azure_blob, ...) own transport, authentication,
// listing pagination, object GET, error classification, and declarative
// capabilities. The shared object-store adapter owns provider-independent
// sync semantics: bounded/resumable complete listing scans, deterministic
// manifests, streamed SHA-256 verification, content-addressed staging,
// complete-scan delete inference, and provider-tagged checkpoints. See
// docs/connectors/cloud-connector-abstraction.md and docs/connectors/cloud-object-storage-connectors.md.

const (
	defaultObjectMaxObjectBytes = int64(256 << 20)
	maxObjectResponseBytes      = int64(32 << 20)
	maxObjectErrorBytes         = int64(64 << 10)
)

// ObjectCapabilities declares provider behavior the shared adapter and
// operator documentation can rely on. Values are declarative only; providers
// never expose free-form hooks through this structure.
type ObjectCapabilities struct {
	VersionIdentity  bool     `json:"versionIdentity"`
	DeleteMarkers    bool     `json:"deleteMarkers"`
	VersionedListing bool     `json:"versionedListing"`
	ResumableListing bool     `json:"resumableListing"`
	Checksums        []string `json:"checksums,omitempty"`
	ConditionalGet   bool     `json:"conditionalGet"`
	MaxObjectBytes   int64    `json:"maxObjectBytes"`
}

// ObjectRetryPolicy bounds transport retries within one client call.
type ObjectRetryPolicy struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// ObjectStoreConfig is the validated, non-secret configuration shared by
// object-store drivers and the shared adapter. Secret values are supplied
// separately as per-attempt Credentials and never stored on the config.
type ObjectStoreConfig struct {
	Provider string

	// Provider addressing identity (non-secret; part of sourceIdentityHash).
	Project   string // GCS
	Account   string // Azure Blob
	Container string // Azure Blob
	Bucket    string // GCS (and S3)
	Region    string // optional provider region
	Endpoint  string
	Prefix    string

	Include []string
	Exclude []string

	Versioning      string // requested: auto | required | disabled
	VersioningState string // effective: generation | etag
	ListingMode     string // effective listing mode: objects

	OnDelete          string // delete | retain
	MaxObjectBytes    int64
	AllowInsecureHTTP bool
	Retry             ObjectRetryPolicy

	AuthMode string
	TenantID string
	ClientID string
}

// ObjectClientOptions supplies testable time/transport dependencies. Zero
// values use the wall clock, real timers, and a secure default HTTP client.
// TokenEndpoint overrides the provider OAuth token endpoint for deterministic
// in-process tests and controlled emulators only; it is never read from a
// connector declaration or secret.
type ObjectClientOptions struct {
	HTTPClient    *http.Client
	Now           func() time.Time
	Sleep         func(ctx context.Context, d time.Duration) error
	TokenEndpoint string
}

// ObjectListItem is one provider listing entry (full object key, not a
// relative path; the shared scanner applies prefix/include/exclude and path
// normalization).
type ObjectListItem struct {
	Key       string
	Size      int64
	VersionID string
	ETag      string
	Checksum  string
	Type      string // optional provider object type (for example Azure BlobType)
}

// ObjectListRequest asks for one bounded listing page.
type ObjectListRequest struct {
	Prefix   string
	Cursor   string
	PageSize int
}

// ObjectListPage is one listing page. A non-empty NextCursor means more
// pages remain; drivers must fail rather than silently truncate.
type ObjectListPage struct {
	Items      []ObjectListItem
	NextCursor string
}

// ObjectRef identifies one planned object for a verified streaming GET.
type ObjectRef struct {
	Key       string
	VersionID string
	ETag      string
	Size      int64
}

// ObjectObserved reports response-side metadata observed while streaming an
// object. DeclaredSize is -1 when the provider did not send Content-Length.
type ObjectObserved struct {
	DeclaredSize int64
	VersionID    string
	ETag         string
}

// ObjectReader streams one object and reports observed metadata. The shared
// adapter hashes the exact bytes read and verifies them against the planned
// listing identity before staging.
type ObjectReader interface {
	io.ReadCloser
	Observed() ObjectObserved
}

// ObjectClient is an authenticated provider client bound to one validated
// configuration and one attempt's resolved credentials.
type ObjectClient interface {
	List(ctx context.Context, req ObjectListRequest) (ObjectListPage, error)
	OpenObject(ctx context.Context, ref ObjectRef) (ObjectReader, error)
	Close() error
}

// ObjectStoreDriver owns provider protocol, config validation, identity, and
// credential handling behind the shared object-store adapter.
type ObjectStoreDriver interface {
	Type() string
	Capabilities() ObjectCapabilities
	ConfigFromConnector(decl client.Connector) (ObjectStoreConfig, error)
	Open(ctx context.Context, cfg ObjectStoreConfig, creds Credentials, opts ObjectClientOptions) (ObjectClient, error)
}

// ObjectStoreError is a classified provider client failure. Code matches the
// ADR 0008 error vocabulary; Message never contains credentials, signed URLs,
// or response bodies. ExpiredCursor marks a listing page token that a driver
// can safely restart from the beginning once.
type ObjectStoreError struct {
	Code          string
	Message       string
	Retryable     bool
	StatusCode    int
	ProviderCode  string
	ExpiredCursor bool
}

func (e *ObjectStoreError) Error() string {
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
func (e *ObjectStoreError) AdapterError() *AdapterError {
	if e == nil {
		return nil
	}
	return &AdapterError{Code: e.Code, Message: e.Message, Retryable: e.Retryable}
}

// Unwrap exposes the shared AdapterError classification so the connector
// service records the stable code and retryability.
func (e *ObjectStoreError) Unwrap() error { return e.AdapterError() }

func objectConfigError(message string) *ObjectStoreError {
	return &ObjectStoreError{Code: DiagInvalidConnector, Message: message, Retryable: false}
}

func objectErrorCode(err error) string {
	var oe *ObjectStoreError
	if errors.As(err, &oe) {
		return oe.Code
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func objectErrorRetryable(err error) bool {
	var oe *ObjectStoreError
	if errors.As(err, &oe) {
		return oe.Retryable
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Retryable
	}
	return false
}

func isExpiredObjectCursor(err error) bool {
	var oe *ObjectStoreError
	return errors.As(err, &oe) && oe.ExpiredCursor
}

var errObjectRedirectRefused = errors.New("object-store redirect to a different origin refused")

// objectHTTPClient applies the shared redirect policy: at most five
// redirects, only within the same scheme and host as the original request, so
// Authorization/SAS/signing headers are never forwarded across origins.
func objectHTTPClient(original *http.Client) *http.Client {
	var c http.Client
	if original != nil {
		c = *original
		if tr, ok := c.Transport.(*http.Transport); ok && tr != nil {
			clone := tr.Clone()
			clone.DisableCompression = true
			c.Transport = clone
		}
	} else if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		clone := tr.Clone()
		clone.DisableCompression = true
		c.Transport = clone
	} else {
		c.Transport = http.DefaultTransport
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errObjectRedirectRefused
		}
		if len(via) == 0 {
			return nil
		}
		first := via[0].URL
		if !strings.EqualFold(first.Scheme, req.URL.Scheme) || !strings.EqualFold(first.Host, req.URL.Host) {
			return errObjectRedirectRefused
		}
		return nil
	}
	return &c
}

// objectClassifyTransportError maps a transport error to the shared error
// vocabulary without echoing unredacted URLs or credential material.
func objectClassifyTransportError(err error, label, redactedMessage string) *ObjectStoreError {
	if errors.Is(err, errObjectRedirectRefused) {
		return &ObjectStoreError{Code: "source_unreachable", Message: label + " redirect to a different origin was refused", Retryable: false}
	}
	if errors.Is(err, context.Canceled) {
		return &ObjectStoreError{Code: "cancelled", Message: label + " request cancelled", Retryable: false}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &ObjectStoreError{Code: "source_timeout", Message: label + " request timed out", Retryable: true}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &ObjectStoreError{Code: "source_timeout", Message: label + " request timed out", Retryable: true}
	}
	return &ObjectStoreError{Code: "source_unreachable", Message: redactedMessage, Retryable: true}
}

func objectCtxErrAsAdapterError(ctx context.Context, provider string) error {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return &AdapterError{Code: "source_timeout", Message: provider + " operation timed out", Retryable: true}
		}
		return &AdapterError{Code: "cancelled", Message: provider + " operation cancelled", Retryable: false}
	}
	return &AdapterError{Code: "cancelled", Message: provider + " operation cancelled", Retryable: false}
}

func objectBackoff(policy ObjectRetryPolicy, attempt int) time.Duration {
	d := policy.InitialBackoff
	if d <= 0 {
		d = 50 * time.Millisecond
	}
	max := policy.MaxBackoff
	if max <= 0 {
		max = time.Minute
	}
	for i := 1; i < attempt; i++ {
		if d >= max/2 {
			return max
		}
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}

func objectSleep(ctx context.Context, sleep func(context.Context, time.Duration) error, d time.Duration) error {
	if sleep != nil {
		return sleep(ctx, d)
	}
	return sleepWithContext(ctx, d)
}

// objectRetryPolicyFromDecl parses policy.retry into the shared retry policy.
func objectRetryPolicyFromDecl(decl client.Connector) (ObjectRetryPolicy, error) {
	policy := ObjectRetryPolicy{MaxAttempts: 1, InitialBackoff: time.Second, MaxBackoff: time.Minute}
	if decl.Policy == nil {
		return policy, nil
	}
	if decl.Policy.Retry.MaxAttempts > 0 {
		policy.MaxAttempts = decl.Policy.Retry.MaxAttempts
	}
	if decl.Policy.Retry.InitialBackoff != "" {
		d, err := time.ParseDuration(decl.Policy.Retry.InitialBackoff)
		if err != nil || d <= 0 {
			return ObjectRetryPolicy{}, objectConfigError("policy.retry.initialBackoff must be a positive duration")
		}
		policy.InitialBackoff = d
	}
	if decl.Policy.Retry.MaxBackoff != "" {
		d, err := time.ParseDuration(decl.Policy.Retry.MaxBackoff)
		if err != nil || d <= 0 {
			return ObjectRetryPolicy{}, objectConfigError("policy.retry.maxBackoff must be a positive duration")
		}
		policy.MaxBackoff = d
	}
	if policy.MaxAttempts < 1 || policy.MaxAttempts > 10 {
		return ObjectRetryPolicy{}, objectConfigError(fmt.Sprintf("retry.maxAttempts must be between 1 and 10, got %d", policy.MaxAttempts))
	}
	if policy.InitialBackoff > policy.MaxBackoff {
		return ObjectRetryPolicy{}, objectConfigError("retry.initialBackoff must be <= retry.maxBackoff")
	}
	return policy, nil
}

// validateObjectCommonConfig validates fields shared by cloud object-store
// drivers; provider-specific addressing/auth defaults are applied before this
// call.
func validateObjectCommonConfig(cfg ObjectStoreConfig) error {
	if cfg.Provider == "" {
		return objectConfigError("object-store provider is required")
	}
	if cfg.Prefix == "" {
		return objectConfigError("source.prefix is required")
	}
	if err := validateRelativePrefix(cfg.Prefix, true); err != nil {
		return objectConfigError(err.Error())
	}
	for _, p := range append(append([]string(nil), cfg.Include...), cfg.Exclude...) {
		if p == "" || len(p) > maxPatternLength || strings.ContainsAny(p, `/\`) || strings.Contains(p, "..") {
			return objectConfigError(fmt.Sprintf("invalid path pattern %q", p))
		}
		if _, err := pathpkg.Match(p, "x"); err != nil {
			return objectConfigError(fmt.Sprintf("invalid path glob %q: %v", p, err))
		}
	}
	switch cfg.VersioningState {
	case "generation", "etag":
	default:
		return objectConfigError(fmt.Sprintf("invalid effective versioning state %q", cfg.VersioningState))
	}
	if cfg.ListingMode == "" {
		cfg.ListingMode = "objects"
	}
	if cfg.ListingMode != "objects" {
		return objectConfigError(fmt.Sprintf("unsupported object listing mode %q", cfg.ListingMode))
	}
	switch cfg.OnDelete {
	case "delete", "retain":
	default:
		return objectConfigError(fmt.Sprintf("invalid onDelete policy %q; allowed: delete, retain", cfg.OnDelete))
	}
	if cfg.MaxObjectBytes < 0 || cfg.MaxObjectBytes > HardMaxBytes {
		return objectConfigError(fmt.Sprintf("maxObjectBytes must be positive and at most %d", int64(HardMaxBytes)))
	}
	if cfg.Retry.MaxAttempts < 1 || cfg.Retry.MaxAttempts > 10 {
		return objectConfigError(fmt.Sprintf("retry.maxAttempts must be between 1 and 10, got %d", cfg.Retry.MaxAttempts))
	}
	if cfg.Retry.InitialBackoff < 0 || cfg.Retry.MaxBackoff < 0 || cfg.Retry.InitialBackoff > cfg.Retry.MaxBackoff {
		return objectConfigError("retry backoff durations must be positive and initialBackoff <= maxBackoff")
	}
	return nil
}
