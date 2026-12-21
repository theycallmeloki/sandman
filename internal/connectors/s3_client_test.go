package connectors

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
)

func testS3Creds() Credentials {
	return Credentials{
		S3AccessKeyID:     "test-access-key",
		S3SecretAccessKey: "test-secret-key",
		S3SessionToken:    "test-session-token",
	}
}

type sleepRecorder struct {
	mu     sync.Mutex
	delays []time.Duration
}

func (r *sleepRecorder) sleep(_ context.Context, d time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delays = append(r.delays, d)
	return nil
}

func (r *sleepRecorder) recorded() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.delays...)
}

func newTestS3Client(t *testing.T, endpoint string, mutate func(*S3Config), opts S3ClientOptions) *S3Client {
	t.Helper()
	cfg := S3Config{
		Endpoint:          endpoint,
		Region:            "us-east-1",
		Bucket:            "raw",
		Prefix:            "inbox/",
		PathStyle:         true,
		AllowInsecureHTTP: true,
		Versioning:        "disabled",
		MaxObjectBytes:    defaultS3MaxObjectBytes,
		Retry:             S3RetryPolicy{MaxAttempts: 1, InitialBackoff: time.Millisecond, MaxBackoff: time.Second},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	if opts.Sleep == nil {
		opts.Sleep = (&sleepRecorder{}).sleep
	}
	c, err := NewS3Client(cfg, testS3Creds(), opts)
	if err != nil {
		t.Fatalf("NewS3Client: %v", err)
	}
	return c
}

func s3ErrorCode(err error) string {
	var se *S3Error
	if errors.As(err, &se) {
		return se.Code
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func s3ErrorRetryable(err error) bool {
	var se *S3Error
	if errors.As(err, &se) {
		return se.Retryable
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Retryable
	}
	return false
}

func TestS3SignV4KnownAWSVector(t *testing.T) {
	// AWS S3 SigV4 documentation example: GET /test.txt with Range and empty
	// payload (20130524T000000Z, us-east-1).
	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	auth := s3SignV4(
		now,
		"us-east-1",
		"AKIAIOSFODNN7EXAMPLE",
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"",
		"GET",
		"/test.txt",
		"",
		"examplebucket.s3.amazonaws.com",
		s3EmptyPayloadSHA256,
		map[string]string{"range": "bytes=0-9"},
	)
	const want = "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if auth != want {
		t.Fatalf("SigV4 authorization mismatch:\n got: %s\nwant: %s", auth, want)
	}
}

func TestS3ConfigValidationAndEndpointSafety(t *testing.T) {
	decl := client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       "docs",
		Source: client.ConnectorSource{
			Type:   "s3",
			Bucket: "raw",
			Prefix: "inbox/",
			Credentials: &client.ConnectorS3Credentials{
				AccessKeyID:     &client.ConnectorSecretRef{SecretRef: "ak"},
				SecretAccessKey: &client.ConnectorSecretRef{SecretRef: "sk"},
			},
		},
		Target: client.ConnectorTarget{Repository: "docs", Branch: "master"},
	}
	cfg, err := S3ConfigFromConnector(decl)
	if err != nil {
		t.Fatalf("S3ConfigFromConnector: %v", err)
	}
	if cfg.Region == "" || cfg.Versioning != "auto" || cfg.OnDelete != "delete" || cfg.MaxObjectBytes != defaultS3MaxObjectBytes {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
	if cfg.Retry.MaxAttempts != 1 || cfg.Retry.InitialBackoff != time.Second {
		t.Fatalf("retry defaults = %+v", cfg.Retry)
	}

	cases := []struct {
		name string
		cfg  S3Config
		code string
	}{
		{
			name: "plaintext remote endpoint",
			cfg:  S3Config{Endpoint: "http://minio.example.test:9000", Bucket: "raw", Prefix: "inbox/"},
			code: DiagInvalidConnector,
		},
		{
			name: "userinfo in endpoint",
			cfg:  S3Config{Endpoint: "https://user:pass@minio.example.test:9000", Bucket: "raw", Prefix: "inbox/"},
			code: DiagSecretValue,
		},
		{
			name: "link-local metadata endpoint",
			cfg:  S3Config{Endpoint: "https://169.254.169.254", Bucket: "raw", Prefix: "inbox/"},
			code: DiagInvalidConnector,
		},
		{
			name: "endpoint query",
			cfg:  S3Config{Endpoint: "https://minio.example.test:9000?x=1", Bucket: "raw", Prefix: "inbox/"},
			code: DiagInvalidConnector,
		},
		{
			name: "unsafe prefix",
			cfg:  S3Config{Endpoint: "https://minio.example.test:9000", Bucket: "raw", Prefix: "../etc/"},
			code: DiagInvalidConnector,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewS3Client(tc.cfg, testS3Creds(), S3ClientOptions{})
			if err == nil || s3ErrorCode(err) != tc.code {
				t.Fatalf("NewS3Client err = %v (code %q), want code %q", err, s3ErrorCode(err), tc.code)
			}
		})
	}

	// Credentials are required and fail closed before any request.
	_, err = NewS3Client(S3Config{Endpoint: "https://minio.example.test:9000", Bucket: "raw", Prefix: "inbox/"}, Credentials{}, S3ClientOptions{})
	if err == nil || s3ErrorCode(err) != "credentials_unavailable" {
		t.Fatalf("missing credentials err = %v", err)
	}
	// Loopback/LAN plaintext requires explicit allowInsecureHttp and pathStyle.
	if _, err := NewS3Client(S3Config{Endpoint: "http://127.0.0.1:9000", Bucket: "raw", Prefix: "inbox/", AllowInsecureHTTP: true}, testS3Creds(), S3ClientOptions{}); err == nil || s3ErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("IP endpoint without pathStyle err = %v", err)
	}
}

func TestS3ListObjectsV2Pagination(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setPageSize(2)
	fake.setLive(
		fakeObject("inbox/a.txt", []byte("a")),
		fakeObject("inbox/b.txt", []byte("bb")),
		fakeObject("inbox/c.txt", []byte("ccc")),
		fakeObject("inbox/d.txt", []byte("dddd")),
		fakeObject("other/z.txt", []byte("z")),
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	client := newTestS3Client(t, srv.URL, nil, S3ClientOptions{})

	var keys []string
	var tokens []string
	req := S3ListRequest{Prefix: "inbox/"}
	for pageNum := 0; pageNum < 10; pageNum++ {
		page, err := client.ListObjectsV2(context.Background(), req)
		if err != nil {
			t.Fatalf("ListObjectsV2 page %d: %v", pageNum, err)
		}
		for _, e := range page.Entries {
			keys = append(keys, e.Key)
			if e.Size < 0 || e.ETag == "" || !e.LastModified.Equal(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)) {
				t.Fatalf("unexpected listing entry: %+v", e)
			}
		}
		if !page.IsTruncated {
			break
		}
		if page.NextContinuationToken == "" {
			t.Fatal("truncated page with empty continuation token")
		}
		tokens = append(tokens, page.NextContinuationToken)
		req.ContinuationToken = page.NextContinuationToken
	}
	wantKeys := []string{"inbox/a.txt", "inbox/b.txt", "inbox/c.txt", "inbox/d.txt"}
	if strings.Join(keys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("keys = %v, want %v", keys, wantKeys)
	}
	if strings.Join(tokens, ",") != "tok-2" {
		t.Fatalf("tokens = %v", tokens)
	}

	reqs := fake.requestLog()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	for i, r := range reqs {
		if r.Method != http.MethodGet || r.Path != "/raw" {
			t.Fatalf("request %d path = %s %s", i, r.Method, r.Path)
		}
		if r.Query.Get("list-type") != "2" || r.Query.Get("prefix") != "inbox/" {
			t.Fatalf("request %d query = %v", i, r.Query)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=test-access-key/") {
			t.Fatalf("request %d missing SigV4 authorization: %q", i, r.Header.Get("Authorization"))
		}
		if r.Header.Get("x-amz-content-sha256") != s3EmptyPayloadSHA256 {
			t.Fatalf("request %d payload hash = %q", i, r.Header.Get("x-amz-content-sha256"))
		}
		if r.Header.Get("x-amz-security-token") != "test-session-token" {
			t.Fatalf("request %d session token header = %q", i, r.Header.Get("x-amz-security-token"))
		}
	}
	if reqs[0].Query.Get("continuation-token") != "" || reqs[1].Query.Get("continuation-token") != "tok-2" {
		t.Fatalf("continuation token progression = %q, %q", reqs[0].Query.Get("continuation-token"), reqs[1].Query.Get("continuation-token"))
	}

	// Invalid/expired token response maps to invalid_connector with provider code.
	_, err := client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/", ContinuationToken: "expired-token"})
	var se *S3Error
	if !errors.As(err, &se) || se.Code != DiagInvalidConnector || se.ProviderCode != "InvalidArgument" {
		t.Fatalf("invalid token err = %#v", err)
	}
}

func TestS3ListObjectVersionsPaginationAndMarkers(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setVersioning("Enabled")
	fake.setPageSize(2)
	fake.setVersions(
		fakeS3Object{Key: "inbox/a.txt", VersionID: "v1", ETag: `"e1"`, Data: []byte("old"), IsLatest: false, LastModified: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)},
		fakeS3Object{Key: "inbox/a.txt", VersionID: "v2", ETag: `"e2"`, Data: []byte("new"), IsLatest: true, LastModified: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		fakeS3Object{Key: "inbox/b.txt", VersionID: "d1", IsLatest: true, DeleteMarker: true, LastModified: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		fakeS3Object{Key: "inbox/c.txt", VersionID: "v3", ETag: `"e3"`, Data: []byte("c"), IsLatest: true, LastModified: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	client := newTestS3Client(t, srv.URL, func(c *S3Config) { c.Versioning = "auto" }, S3ClientOptions{})

	state, mode, err := client.DetectVersioning(context.Background())
	if err != nil || state != S3VersioningEnabled || mode != S3ListModeVersions {
		t.Fatalf("DetectVersioning = %s %s %v", state, mode, err)
	}

	var entries []S3ListEntry
	req := S3ListRequest{Prefix: "inbox/"}
	for pageNum := 0; pageNum < 10; pageNum++ {
		page, err := client.ListObjectVersions(context.Background(), req)
		if err != nil {
			t.Fatalf("ListObjectVersions page %d: %v", pageNum, err)
		}
		entries = append(entries, page.Entries...)
		if !page.IsTruncated {
			break
		}
		req.KeyMarker = page.NextKeyMarker
		req.VersionIDMarker = page.NextVersionIDMarker
	}
	if len(entries) != 4 {
		t.Fatalf("entries = %d, want 4: %+v", len(entries), entries)
	}
	if entries[0].Key != "inbox/a.txt" || entries[0].VersionID != "v1" || entries[0].IsLatest {
		t.Fatalf("entry 0 = %+v", entries[0])
	}
	if !entries[2].DeleteMarker || entries[2].VersionID != "d1" || entries[2].Key != "inbox/b.txt" {
		t.Fatalf("delete marker entry = %+v", entries[2])
	}
	reqs := fake.requestLog()
	if len(reqs) != 3 { // versioning probe + 2 pages
		t.Fatalf("requests = %d, want 3", len(reqs))
	}
	if !reqs[0].Query.Has("versioning") {
		t.Fatalf("first request did not probe versioning: %v", reqs[0].Query)
	}
	if !reqs[1].Query.Has("versions") || reqs[1].Query.Get("key-marker") != "" {
		t.Fatalf("second request query = %v", reqs[1].Query)
	}
	if !reqs[2].Query.Has("versions") || reqs[2].Query.Get("key-marker") != "inbox/a.txt" || reqs[2].Query.Get("version-id-marker") != "v2" {
		t.Fatalf("third request query = %v", reqs[2].Query)
	}
}

func TestS3DetectVersioningModes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		bucket     string
		configured string
		wantState  S3VersioningState
		wantMode   S3ListingMode
		wantErr    string
		wantProbe  bool
	}{
		{name: "auto enabled", bucket: "Enabled", configured: "auto", wantState: S3VersioningEnabled, wantMode: S3ListModeVersions, wantProbe: true},
		{name: "auto suspended", bucket: "Suspended", configured: "auto", wantState: S3VersioningSuspended, wantMode: S3ListModeObjects, wantProbe: true},
		{name: "auto disabled", bucket: "", configured: "auto", wantState: S3VersioningDisabled, wantMode: S3ListModeObjects, wantProbe: true},
		{name: "required enabled", bucket: "Enabled", configured: "required", wantState: S3VersioningEnabled, wantMode: S3ListModeVersions, wantProbe: true},
		{name: "required disabled", bucket: "", configured: "required", wantErr: DiagInvalidConnector, wantProbe: true},
		{name: "required suspended", bucket: "Suspended", configured: "required", wantErr: DiagInvalidConnector, wantProbe: true},
		{name: "disabled skips probe", bucket: "Enabled", configured: "disabled", wantState: S3VersioningDisabled, wantMode: S3ListModeObjects, wantProbe: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeS3("raw")
			fake.setVersioning(tc.bucket)
			srv := newFakeS3Server(fake)
			defer srv.Close()
			client := newTestS3Client(t, srv.URL, func(c *S3Config) { c.Versioning = tc.configured }, S3ClientOptions{})
			state, mode, err := client.DetectVersioning(context.Background())
			if tc.wantErr != "" {
				if err == nil || s3ErrorCode(err) != tc.wantErr {
					t.Fatalf("err = %v (code %q), want %q", err, s3ErrorCode(err), tc.wantErr)
				}
			} else if err != nil || state != tc.wantState || mode != tc.wantMode {
				t.Fatalf("DetectVersioning = %s %s %v, want %s %s", state, mode, err, tc.wantState, tc.wantMode)
			}
			reqs := fake.requestLog()
			probed := len(reqs) > 0
			if probed != tc.wantProbe {
				t.Fatalf("probed = %v, want %v (%d requests)", probed, tc.wantProbe, len(reqs))
			}
		})
	}
}

func TestS3RetriesAndErrorClassification(t *testing.T) {
	t.Run("throttle retries with bounded backoff", func(t *testing.T) {
		fake := newFakeS3("raw")
		fake.setLive(fakeObject("inbox/a.txt", []byte("a")))
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
			if call == 1 {
				writeS3TestError(w, http.StatusServiceUnavailable, "SlowDown", "slow down")
				return true
			}
			return false
		})
		srv := newFakeS3Server(fake)
		defer srv.Close()
		rec := &sleepRecorder{}
		client := newTestS3Client(t, srv.URL, func(c *S3Config) {
			c.Retry = S3RetryPolicy{MaxAttempts: 2, InitialBackoff: 5 * time.Millisecond, MaxBackoff: time.Second}
		}, S3ClientOptions{Sleep: rec.sleep})
		page, err := client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
		if err != nil || len(page.Entries) != 1 {
			t.Fatalf("retry list = %+v err=%v", page, err)
		}
		if delays := rec.recorded(); len(delays) != 1 || delays[0] != 5*time.Millisecond {
			t.Fatalf("retry delays = %v", delays)
		}
		if n := len(fake.requestLog()); n != 2 {
			t.Fatalf("requests = %d, want 2", n)
		}
	})

	t.Run("auth failure is non-retryable and redacted", func(t *testing.T) {
		const accessSentinel = "S3ACCESS-SENTINEL-9001"
		const secretSentinel = "S3SECRET-SENTINEL-9002"
		const sessionSentinel = "S3SESSION-SENTINEL-9003"
		const bodySentinel = "S3BODY-SENTINEL-9004"
		fake := newFakeS3("raw")
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
			writeS3TestError(w, http.StatusForbidden, "AccessDenied", "denied "+accessSentinel+" "+secretSentinel+" "+sessionSentinel+" "+bodySentinel)
			return true
		})
		srv := newFakeS3Server(fake)
		defer srv.Close()
		creds := Credentials{S3AccessKeyID: accessSentinel, S3SecretAccessKey: secretSentinel, S3SessionToken: sessionSentinel}
		cfg := S3Config{
			Endpoint: srv.URL, Region: "us-east-1", Bucket: "raw", Prefix: "inbox/", PathStyle: true, AllowInsecureHTTP: true,
			Versioning: "disabled", Retry: S3RetryPolicy{MaxAttempts: 3, InitialBackoff: time.Millisecond, MaxBackoff: time.Second},
		}
		client, err := NewS3Client(cfg, creds, S3ClientOptions{Sleep: (&sleepRecorder{}).sleep})
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
		var se *S3Error
		if !errors.As(err, &se) || se.Code != "auth_failed" || se.Retryable || se.StatusCode != 403 || se.ProviderCode != "AccessDenied" {
			t.Fatalf("auth error = %#v", err)
		}
		msg := err.Error()
		for _, sentinel := range []string{accessSentinel, secretSentinel, sessionSentinel, bodySentinel} {
			if strings.Contains(msg, sentinel) {
				t.Fatalf("error leaked %q: %s", sentinel, msg)
			}
		}
		if n := len(fake.requestLog()); n != 1 {
			t.Fatalf("non-retryable auth failure requests = %d, want 1", n)
		}
	})

	t.Run("not found bucket, rate limit, server error", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			status    int
			code      string
			wantCode  string
			retryable bool
			retry     bool
		}{
			{name: "no such bucket", status: 404, code: "NoSuchBucket", wantCode: DiagInvalidConnector, retryable: false},
			{name: "rate limited", status: 429, code: "", wantCode: "rate_limited", retryable: true},
			{name: "server error", status: 500, code: "InternalError", wantCode: "source_unreachable", retryable: true},
			{name: "no such key", status: 404, code: "NoSuchKey", wantCode: "source_changed", retryable: true},
			{name: "invalid argument", status: 400, code: "InvalidArgument", wantCode: DiagInvalidConnector, retryable: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fake := newFakeS3("raw")
				fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
					writeS3TestError(w, tc.status, tc.code, "provider message not echoed")
					return true
				})
				srv := newFakeS3Server(fake)
				defer srv.Close()
				client := newTestS3Client(t, srv.URL, nil, S3ClientOptions{})
				_, err := client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
				if err == nil || s3ErrorCode(err) != tc.wantCode || s3ErrorRetryable(err) != tc.retryable {
					t.Fatalf("err = %v (code %q retry=%v), want code %q retry=%v", err, s3ErrorCode(err), s3ErrorRetryable(err), tc.wantCode, tc.retryable)
				}
				if strings.Contains(err.Error(), "provider message not echoed") {
					t.Fatalf("provider body echoed in error: %v", err)
				}
			})
		}
	})

	t.Run("malformed xml and truncated listing without token", func(t *testing.T) {
		fake := newFakeS3("raw")
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
			w.Header().Set("Content-Type", "application/xml")
			if call == 1 {
				_, _ = io.WriteString(w, `<not-xml`)
			} else {
				_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>`)
			}
			return true
		})
		srv := newFakeS3Server(fake)
		defer srv.Close()
		client := newTestS3Client(t, srv.URL, nil, S3ClientOptions{})
		_, err := client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
		if err == nil || s3ErrorCode(err) != "source_inconsistent" || !s3ErrorRetryable(err) {
			t.Fatalf("malformed xml err = %#v", err)
		}
		_, err = client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
		if err == nil || s3ErrorCode(err) != "source_inconsistent" {
			t.Fatalf("truncated without token err = %#v", err)
		}
	})

	t.Run("timeouts and cancellations", func(t *testing.T) {
		client := newTestS3Client(t, "http://127.0.0.1:1", nil, S3ClientOptions{
			HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return nil, context.DeadlineExceeded
			})},
		})
		_, err := client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
		if err == nil || s3ErrorCode(err) != "source_timeout" || !s3ErrorRetryable(err) {
			t.Fatalf("timeout err = %#v", err)
		}

		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = client.ListObjectsV2(canceled, S3ListRequest{Prefix: "inbox/"})
		if err == nil || s3ErrorCode(err) != "cancelled" || s3ErrorRetryable(err) {
			t.Fatalf("canceled err = %#v", err)
		}
	})

	t.Run("cross-origin redirect refused without forwarding credentials", func(t *testing.T) {
		var targetHits int
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits++
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/raw?list-type=2", http.StatusTemporaryRedirect)
		}))
		defer origin.Close()
		client := newTestS3Client(t, origin.URL, nil, S3ClientOptions{})
		_, err := client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
		if err == nil || s3ErrorCode(err) != "source_unreachable" || s3ErrorRetryable(err) || !strings.Contains(err.Error(), "redirect") {
			t.Fatalf("redirect err = %#v", err)
		}
		if targetHits != 0 {
			t.Fatalf("redirect target received %d requests, want 0", targetHits)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3StreamObjectVerification(t *testing.T) {
	data := []byte("hello-object-content")
	fake := newFakeS3("raw")
	obj := fakeObject("inbox/file.txt", data)
	fake.setLive(obj)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	client := newTestS3Client(t, srv.URL, nil, S3ClientOptions{})

	var dst bytes.Buffer
	meta, err := client.StreamObject(context.Background(), S3ObjectRef{
		Key:  "inbox/file.txt",
		ETag: obj.ETag,
		Size: int64(len(data)),
	}, &dst)
	if err != nil {
		t.Fatalf("StreamObject: %v", err)
	}
	if !bytes.Equal(dst.Bytes(), data) || meta.Size != int64(len(data)) || meta.SHA256 != sha256HexBytes(data) {
		t.Fatalf("downloaded = %+v dst=%q", meta, dst.String())
	}
	if meta.ETag != strings.Trim(obj.ETag, `"`) {
		t.Fatalf("meta etag = %q", meta.ETag)
	}
	reqs := fake.requestLog()
	if len(reqs) != 1 || reqs[0].Path != "/raw/inbox/file.txt" || reqs[0].Query.Get("versionId") != "" {
		t.Fatalf("get requests = %+v", reqs)
	}

	// Versioned GET pins VersionId and verifies the response header.
	verObj := fakeObject("inbox/versioned.txt", data)
	verObj.VersionID = "v1"
	fake.setVersioning("Enabled")
	fake.setVersions(verObj)
	clientV := newTestS3Client(t, srv.URL, func(c *S3Config) { c.Versioning = "auto" }, S3ClientOptions{})
	var vdst bytes.Buffer
	vmeta, err := clientV.StreamObject(context.Background(), S3ObjectRef{
		Key:       "inbox/versioned.txt",
		VersionID: "v1",
		ETag:      verObj.ETag,
		Size:      int64(len(data)),
	}, &vdst)
	if err != nil {
		t.Fatalf("versioned StreamObject: %v", err)
	}
	if vmeta.VersionID != "v1" || vmeta.SHA256 != sha256HexBytes(data) {
		t.Fatalf("versioned meta = %+v", vmeta)
	}
	reqs = fake.requestLog()
	last := reqs[len(reqs)-1]
	if last.Query.Get("versionId") != "v1" {
		t.Fatalf("versioned GET query = %v", last.Query)
	}

	// Wrong planned size fails before returning bytes, retryable source_changed.
	var empty bytes.Buffer
	_, err = client.StreamObject(context.Background(), S3ObjectRef{
		Key:  "inbox/file.txt",
		ETag: obj.ETag,
		Size: int64(len(data)) + 10,
	}, &empty)
	if err == nil || s3ErrorCode(err) != "source_changed" || !s3ErrorRetryable(err) || empty.Len() != 0 {
		t.Fatalf("size mismatch err = %#v dst=%d", err, empty.Len())
	}

	// Wrong ETag header fails; a single retry succeeds when the server stabilizes.
	callCount := 0
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		if r.URL.Path != "/raw/inbox/file.txt" {
			return false
		}
		callCount++
		if callCount == 1 {
			w.Header().Set("ETag", `"different"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return true
		}
		return false
	})
	clientRetry := newTestS3Client(t, srv.URL, func(c *S3Config) {
		c.Retry = S3RetryPolicy{MaxAttempts: 2, InitialBackoff: time.Millisecond, MaxBackoff: time.Second}
	}, S3ClientOptions{Sleep: (&sleepRecorder{}).sleep})
	var retryDst bytes.Buffer
	if _, err := clientRetry.StreamObject(context.Background(), S3ObjectRef{
		Key: "inbox/file.txt", ETag: obj.ETag, Size: int64(len(data)),
	}, &retryDst); err != nil || !bytes.Equal(retryDst.Bytes(), data) {
		t.Fatalf("etag retry stream err=%v data=%q", err, retryDst.String())
	}
	fake.setHook(nil)

	// VersionId mismatch header is a source_changed error.
	clientNoRetry := newTestS3Client(t, srv.URL, func(c *S3Config) { c.Versioning = "auto" }, S3ClientOptions{})
	_, err = clientNoRetry.StreamObject(context.Background(), S3ObjectRef{
		Key: "inbox/versioned.txt", VersionID: "v1", Size: int64(len(data)),
	}, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("version header match should succeed: %v", err)
	}
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		w.Header().Set("x-amz-version-id", "other-version")
		w.Header().Set("ETag", verObj.ETag)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return true
	})
	var mismatch bytes.Buffer
	_, err = clientNoRetry.StreamObject(context.Background(), S3ObjectRef{
		Key: "inbox/versioned.txt", VersionID: "v1", Size: int64(len(data)),
	}, &mismatch)
	if err == nil || s3ErrorCode(err) != "source_changed" || !s3ErrorRetryable(err) {
		t.Fatalf("version mismatch err = %#v", err)
	}
	fake.setHook(nil)

	// Streaming size truncation (unknown Content-Length, chunked) fails verify.
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		_, _ = w.Write([]byte("short"))
		return true
	})
	var truncated bytes.Buffer
	_, err = client.StreamObject(context.Background(), S3ObjectRef{
		Key: "inbox/file.txt", Size: int64(len(data)),
	}, &truncated)
	if err == nil || s3ErrorCode(err) != "source_changed" || !s3ErrorRetryable(err) {
		t.Fatalf("truncated stream err = %#v", err)
	}

	// Streaming maxObjectBytes bound.
	clientSmall := newTestS3Client(t, srv.URL, func(c *S3Config) { c.MaxObjectBytes = 4 }, S3ClientOptions{})
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		_, _ = w.Write(data)
		return true
	})
	_, err = clientSmall.StreamObject(context.Background(), S3ObjectRef{
		Key: "inbox/file.txt", Size: -1,
	}, &bytes.Buffer{})
	if err == nil || s3ErrorCode(err) != "bounds_exceeded" || s3ErrorRetryable(err) {
		t.Fatalf("stream bound err = %#v", err)
	}
	fake.setHook(nil)

	// Missing object/version maps to retryable source_changed.
	_, err = client.StreamObject(context.Background(), S3ObjectRef{Key: "inbox/missing.txt", Size: 1}, &bytes.Buffer{})
	if err == nil || s3ErrorCode(err) != "source_changed" || !s3ErrorRetryable(err) {
		t.Fatalf("missing object err = %#v", err)
	}
	_, err = client.StreamObject(context.Background(), S3ObjectRef{Key: "inbox/versioned.txt", VersionID: "missing", Size: 1}, &bytes.Buffer{})
	if err == nil || s3ErrorCode(err) != "source_changed" || !s3ErrorRetryable(err) {
		t.Fatalf("missing version err = %#v", err)
	}
}

func TestS3CredentialsViaSecretReferencesAndRedaction(t *testing.T) {
	const accessSentinel = "sentinel-access-value-ce1"
	const secretSentinel = "sentinel-secret-value-ce1"
	const sessionSentinel = "sentinel-session-value-ce1"
	fake := newFakeS3("raw")
	fake.setLive(fakeObject("inbox/a.txt", []byte("a")))
	srv := newFakeS3Server(fake)
	defer srv.Close()

	doc := fmt.Sprintf(`apiVersion: sandman.connectors/v1
kind: Connector
name: docs-s3
source:
  type: s3
  endpoint: %s
  region: us-east-1
  bucket: raw
  prefix: inbox/
  pathStyle: true
  allowInsecureHttp: true
  versioning: disabled
  credentials:
    accessKeyId:
      secretRef: s3-access
    secretAccessKey:
      secretRef: s3-secret
    sessionToken:
      secretRef: s3-session
target:
  repository: docs
  branch: master
`, srv.URL)
	decl, rep := Parse("test.yaml", []byte(doc))
	if !rep.Valid {
		t.Fatalf("parse failed: %+v", rep.Diagnostics)
	}
	secrets := map[string]map[string]string{
		"s3-access":  {"accessKeyId": accessSentinel},
		"s3-secret":  {"secretAccessKey": secretSentinel},
		"s3-session": {"sessionToken": sessionSentinel},
	}
	creds, statuses, resErr := ResolveSecrets(*decl, secretLookupFromMap(secrets))
	if resErr != nil || len(statuses) != 3 {
		t.Fatalf("ResolveSecrets statuses=%+v err=%+v", statuses, resErr)
	}
	rawStatuses := fmt.Sprintf("%+v", statuses)
	for _, sentinel := range []string{accessSentinel, secretSentinel, sessionSentinel} {
		if strings.Contains(rawStatuses, sentinel) {
			t.Fatalf("secret status leaked credential: %s", rawStatuses)
		}
	}

	client, err := NewS3ClientFromConnector(*decl, creds, S3ClientOptions{Sleep: (&sleepRecorder{}).sleep})
	if err != nil {
		t.Fatalf("NewS3ClientFromConnector: %v", err)
	}
	page, err := client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
	if err != nil || len(page.Entries) != 1 {
		t.Fatalf("list = %+v err=%v", page, err)
	}
	reqs := fake.requestLog()
	if len(reqs) == 0 {
		t.Fatal("no requests recorded")
	}
	auth := reqs[0].Header.Get("Authorization")
	if !strings.Contains(auth, "Credential="+accessSentinel+"/") {
		t.Fatalf("authorization missing resolved access key id: %q", auth)
	}
	if reqs[0].Header.Get("x-amz-security-token") != sessionSentinel {
		t.Fatal("session token header not set from secret reference")
	}

	// Provider failures must not leak credentials even if the body contains them.
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		writeS3TestError(w, http.StatusForbidden, "SignatureDoesNotMatch",
			accessSentinel+" "+secretSentinel+" "+sessionSentinel)
		return true
	})
	_, err = client.ListObjectsV2(context.Background(), S3ListRequest{Prefix: "inbox/"})
	if err == nil || s3ErrorCode(err) != "auth_failed" || strings.Contains(err.Error(), accessSentinel) ||
		strings.Contains(err.Error(), secretSentinel) || strings.Contains(err.Error(), sessionSentinel) {
		t.Fatalf("redaction failure: %#v", err)
	}

	// Missing secret fails closed before a client is constructed.
	delete(secrets, "s3-secret")
	_, _, resErr = ResolveSecrets(*decl, secretLookupFromMap(secrets))
	if resErr == nil || resErr.Code != "secret_missing" {
		t.Fatalf("missing secret err = %+v", resErr)
	}
}

func TestS3ClientEndpointURLEncoding(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setLive(fakeObject("inbox/a b+c.txt", []byte("x")))
	srv := newFakeS3Server(fake)
	defer srv.Close()
	client := newTestS3Client(t, srv.URL, nil, S3ClientOptions{})
	var dst bytes.Buffer
	meta, err := client.StreamObject(context.Background(), S3ObjectRef{Key: "inbox/a b+c.txt", Size: 1}, &dst)
	if err != nil || meta.Size != 1 || dst.String() != "x" {
		t.Fatalf("encoded key stream = %+v err=%v", meta, err)
	}
	reqs := fake.requestLog()
	if reqs[len(reqs)-1].RawPath != "/raw/inbox/a%20b%2Bc.txt" {
		t.Fatalf("escaped request path = %q", reqs[len(reqs)-1].RawPath)
	}
	_ = url.Values{}
}
