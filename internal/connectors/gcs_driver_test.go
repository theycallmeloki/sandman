package connectors

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func gcsTestDeclaration(t *testing.T, endpoint string, mutate func(*client.Connector)) *client.Connector {
	t.Helper()
	decl := cloneConnector(*objectFixtureDecl(t, "gcs/service-account.yaml"))
	decl.Source.Endpoint = endpoint
	decl.Source.AllowInsecureHTTP = true
	decl.Policy.Retry.MaxAttempts = 2
	decl.Policy.Retry.InitialBackoff = "10ms"
	decl.Policy.Retry.MaxBackoff = "100ms"
	if mutate != nil {
		mutate(&decl)
	}
	return &decl
}

func gcsTestCredentials(t *testing.T, decl *client.Connector) Credentials {
	t.Helper()
	lookup := fakeGCSSecretLookup(t, "gcs-reader-key", fakeGCSServiceAccountJSON(t))
	creds, _, runErr := ResolveSecrets(*decl, lookup)
	if runErr != nil {
		t.Fatalf("resolve gcs credentials: %+v", runErr)
	}
	return creds
}

func gcsTestClient(t *testing.T, decl *client.Connector, creds Credentials, opts ObjectClientOptions) *GCSClient {
	t.Helper()
	cfg, err := GCSConfigFromConnector(*decl)
	if err != nil {
		t.Fatalf("GCSConfigFromConnector: %v", err)
	}
	c, err := NewGCSClient(cfg, creds, opts)
	if err != nil {
		t.Fatalf("NewGCSClient: %v", err)
	}
	return c
}

func TestGCSDriverConfigCredentialValidationAndEndpointSafety(t *testing.T) {
	decl := gcsTestDeclaration(t, "", nil)
	cfg, err := GCSConfigFromConnector(*decl)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if cfg.Provider != "gcs" || cfg.VersioningState != "generation" || cfg.ListingMode != "objects" || cfg.Retry.MaxAttempts != 2 {
		t.Fatalf("cfg = %+v", cfg)
	}
	if _, err := NewGCSClient(cfg, Credentials{}, ObjectClientOptions{}); objectErrorCode(err) != "credentials_unavailable" {
		t.Fatalf("missing credential err = %v", err)
	}
	for _, raw := range []string{
		"not-json",
		`{"type":"authorized_user","client_email":"a@b","private_key":"x"}`,
		`{"type":"service_account","client_email":"bad-email","private_key":"x"}`,
		`{"type":"service_account","client_email":"a@b","private_key":"not-a-key"}`,
	} {
		_, err := NewGCSClient(cfg, Credentials{GCSServiceAccountJSON: raw}, ObjectClientOptions{})
		if objectErrorCode(err) != "credentials_unavailable" {
			t.Fatalf("malformed service account %q err = %v", raw, err)
		}
	}
	// Service-account JSON token_uri cannot redirect credential exchange.
	if _, err := parseGCSServiceAccount(`{"type":"service_account","client_email":"a@b","private_key":"x","token_uri":"https://evil.example.test/token"}`); err == nil {
		t.Fatal("unexpected service account with non-Google token_uri accepted")
	}
	if email, err := ParseGCSServiceAccountEmail(fakeGCSServiceAccountJSON(t)); err != nil || email != "connector-test@example.invalid" {
		t.Fatalf("service account email = %q err=%v", email, err)
	}

	cases := []struct {
		name   string
		mutate func(*client.Connector)
		code   string
	}{
		{"remote plaintext endpoint", func(d *client.Connector) { d.Source.Endpoint = "http://storage.example.test" }, DiagInvalidConnector},
		{"metadata endpoint", func(d *client.Connector) { d.Source.Endpoint = "https://169.254.169.254" }, DiagInvalidConnector},
		{"endpoint userinfo", func(d *client.Connector) { d.Source.Endpoint = "https://user:pass@storage.example.test" }, DiagSecretValue},
		{"endpoint query", func(d *client.Connector) { d.Source.Endpoint = "https://storage.example.test?x=1" }, DiagInvalidConnector},
		{"invalid project", func(d *client.Connector) { d.Source.Project = "../bad" }, DiagInvalidConnector},
		{"invalid bucket", func(d *client.Connector) { d.Source.Bucket = "Bad_Bucket" }, DiagInvalidConnector},
		{"unsafe prefix", func(d *client.Connector) { d.Source.Prefix = "../inbox/" }, DiagInvalidConnector},
		{"invalid versioning", func(d *client.Connector) { d.Source.Versioning = "sometimes" }, DiagInvalidConnector},
		{"invalid auth mode", func(d *client.Connector) { d.Source.Auth.Mode = "hmac" }, DiagInvalidConnector},
		{"missing secret ref", func(d *client.Connector) { d.Source.Auth.Credentials = nil }, DiagInvalidConnector},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := gcsTestDeclaration(t, "", tc.mutate)
			_, err := GCSConfigFromConnector(*d)
			if err == nil || objectErrorCode(err) != tc.code {
				t.Fatalf("err = %v (code %q), want %q", err, objectErrorCode(err), tc.code)
			}
		})
	}
}

func TestGCSDriverTokenListGenerationAndObjectGet(t *testing.T) {
	fake := newFakeGCS("raw-documents")
	fake.pageSize = 2
	objA := fake.set("inbox/a.pdf", []byte("alpha"))
	objB := fake.set("inbox/b.json", []byte("beta"))
	objSkip := fake.set("inbox/skip.tmp", []byte("skip"))
	objC := fake.set("inbox/sub/c.pdf", []byte("gamma"))
	srv := newFakeGCSServer(fake)
	defer srv.Close()
	decl := gcsTestDeclaration(t, srv.URL, nil)
	creds := gcsTestCredentials(t, decl)
	rec := &sleepRecorder{}
	cfg, err := GCSConfigFromConnector(*decl)
	if err != nil {
		t.Fatal(err)
	}
	clientIface, err := NewGCSDriver().Open(context.Background(), cfg, creds, ObjectClientOptions{
		TokenEndpoint: srv.URL + "/token",
		Sleep:         rec.sleep,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	gcsClient := clientIface.(*GCSClient)
	if len(fake.tokenForms) != 1 {
		t.Fatalf("token exchange requests = %d", len(fake.tokenForms))
	}
	form := fake.tokenForms[0]
	if form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || form.Get("assertion") == "" {
		t.Fatalf("token form = %v", form)
	}
	parts := strings.Split(form.Get("assertion"), ".")
	if len(parts) != 3 {
		t.Fatalf("assertion not JWT: %q", form.Get("assertion"))
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode JWT payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["iss"] != "connector-test@example.invalid" || claims["scope"] != gcsReadOnlyScope || claims["aud"] != srv.URL+"/token" {
		t.Fatalf("JWT claims = %+v", claims)
	}

	var items []ObjectListItem
	cursor := ""
	pages := 0
	for {
		page, err := gcsClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, Cursor: cursor, PageSize: 1000})
		if err != nil {
			t.Fatalf("List page %d: %v", pages, err)
		}
		pages++
		items = append(items, page.Items...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
		if pages > 10 {
			t.Fatal("pagination did not terminate")
		}
	}
	if pages != 2 || len(items) != 4 {
		t.Fatalf("pages=%d items=%d (%+v)", pages, len(items), items)
	}
	var gotA ObjectListItem
	for _, it := range items {
		if it.Key == "inbox/a.pdf" {
			gotA = it
		}
	}
	if gotA.Key == "" || gotA.Size != int64(len("alpha")) || gotA.VersionID != "1" || gotA.ETag != "etag-1" ||
		gotA.Checksum != objA.md5 {
		t.Fatalf("item a = %+v (fake %+v)", gotA, objA)
	}
	_ = objB
	_ = objSkip
	_ = objC

	reader, err := gcsClient.OpenObject(context.Background(), ObjectRef{Key: "inbox/a.pdf", VersionID: gotA.VersionID, ETag: gotA.ETag, Size: gotA.Size})
	if err != nil {
		t.Fatalf("OpenObject: %v", err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read object: %v", err)
	}
	obs := reader.Observed()
	_ = reader.Close()
	if string(data) != "alpha" || obs.DeclaredSize != 5 || obs.VersionID != "1" || obs.ETag != "etag-1" {
		t.Fatalf("object = %q observed=%+v", data, obs)
	}

	// Replacing the object changes generation: a GET pinned to the planned
	// generation fails source_changed rather than returning new bytes.
	fake.set("inbox/a.pdf", []byte("alpha2"))
	_, err = gcsClient.OpenObject(context.Background(), ObjectRef{Key: "inbox/a.pdf", VersionID: gotA.VersionID, ETag: gotA.ETag, Size: gotA.Size})
	if objectErrorCode(err) != "source_changed" || !objectErrorRetryable(err) {
		t.Fatalf("generation change err = %v (retryable=%v)", err, objectErrorRetryable(err))
	}

	// Response header hints are verified against the planned identity.
	page, err := gcsClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	ref := ObjectRef{Key: "inbox/a.pdf", VersionID: "2", ETag: "etag-2", Size: int64(len("alpha2"))}
	for _, it := range page.Items {
		if it.Key == "inbox/a.pdf" {
			ref.VersionID, ref.ETag, ref.Size = it.VersionID, it.ETag, it.Size
		}
	}
	fake.mu.Lock()
	fake.getETagOverride = `"different-etag"`
	fake.mu.Unlock()
	if _, err := gcsClient.OpenObject(context.Background(), ref); objectErrorCode(err) != "source_changed" {
		t.Fatalf("ETag mismatch err = %v", err)
	}
	fake.mu.Lock()
	fake.getETagOverride = ""
	fake.getContentLengthOverride = "999"
	fake.mu.Unlock()
	if _, err := gcsClient.OpenObject(context.Background(), ref); objectErrorCode(err) != "source_changed" {
		t.Fatalf("Content-Length mismatch err = %v", err)
	}
	fake.mu.Lock()
	fake.getContentLengthOverride = ""
	fake.mu.Unlock()
	r2, err := gcsClient.OpenObject(context.Background(), ref)
	if err != nil {
		t.Fatalf("OpenObject after header reset: %v", err)
	}
	_ = r2.Close()

	// Versioning disabled selects ETag-only change detection and omits
	// generation pinning from listed refs.
	declETag := gcsTestDeclaration(t, srv.URL, func(d *client.Connector) { d.Source.Versioning = "disabled" })
	cfgETag, err := GCSConfigFromConnector(*declETag)
	if err != nil || cfgETag.VersioningState != "etag" {
		t.Fatalf("etag cfg = %+v err=%v", cfgETag, err)
	}
	clientETag := gcsTestClient(t, declETag, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep})
	pageETag, err := clientETag.List(context.Background(), ObjectListRequest{Prefix: cfgETag.Prefix, PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range pageETag.Items {
		if it.Key == "inbox/a.pdf" && it.VersionID != "" {
			t.Fatalf("etag mode retained version id: %+v", it)
		}
	}
}

func TestGCSDriverRetriesAuthTokenErrorsRedirectsAndExpiredCursor(t *testing.T) {
	fake := newFakeGCS("raw-documents")
	fake.set("inbox/a.pdf", []byte("alpha"))
	fake.set("inbox/b.json", []byte("beta"))
	srv := newFakeGCSServer(fake)
	defer srv.Close()
	decl := gcsTestDeclaration(t, srv.URL, nil)
	creds := gcsTestCredentials(t, decl)

	// Retryable 429/5xx responses use bounded backoff.
	fake.failStatuses = []int{429, 500}
	cfg, err := GCSConfigFromConnector(*decl)
	if err != nil {
		t.Fatal(err)
	}
	rec := &sleepRecorder{}
	retryClientCfg := cfg
	retryClientCfg.Retry.MaxAttempts = 3
	retryClient, err := NewGCSClient(retryClientCfg, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retryClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix}); err != nil {
		t.Fatalf("retry list: %v", err)
	}
	if delays := rec.recorded(); len(delays) != 2 || delays[0] != 10*time.Millisecond || delays[1] != 20*time.Millisecond {
		t.Fatalf("retry delays = %v", delays)
	}

	// Auth failure is non-retryable and redacted; token failures classify
	// invalid grant as auth_failed and transient 5xx as retryable.
	fake.failAuth = true
	authCfg := cfg
	authCfg.Retry.MaxAttempts = 1
	authClient, err := NewGCSClient(authCfg, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix}); objectErrorCode(err) != "auth_failed" || objectErrorRetryable(err) {
		t.Fatalf("auth failure err = %v", err)
	}
	fake.failAuth = false

	fake.tokenStatus = 401
	fake.tokenError = "invalid_grant"
	if _, err := NewGCSDriver().Open(context.Background(), authCfg, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep}); objectErrorCode(err) != "auth_failed" || objectErrorRetryable(err) {
		t.Fatalf("token invalid_grant err = %v", err)
	}
	fake.tokenStatus = 500
	fake.tokenError = "backendError"
	retryCfg := cfg
	retryCfg.Retry.MaxAttempts = 2
	tokenRec := &sleepRecorder{}
	if _, err := NewGCSDriver().Open(context.Background(), retryCfg, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: tokenRec.sleep}); objectErrorCode(err) != "source_unreachable" || !objectErrorRetryable(err) {
		t.Fatalf("token 5xx err = %v", err)
	}
	fake.tokenStatus = 0
	fake.tokenError = ""

	// Cross-origin redirects are refused without forwarding credentials.
	fake.redirectTo = "https://other.example.test/storage/v1/b/raw-documents/o?prefix=inbox/"
	redirClient := gcsTestClient(t, decl, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep})
	if _, err := redirClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix}); objectErrorCode(err) != "source_unreachable" || objectErrorRetryable(err) || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("redirect err = %v", err)
	}
	fake.redirectTo = ""

	// Expired page tokens surface as ExpiredCursor=true and the shared scanner
	// restarts the pure listing scan once from the beginning.
	fake.pageSize = 1
	fake.cursorErrors = 1
	cursorClient := gcsTestClient(t, decl, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep})
	first, err := cursorClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, PageSize: 1000})
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first page = %+v err=%v", first, err)
	}
	_, err = cursorClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, Cursor: first.NextCursor, PageSize: 1000})
	if !isExpiredObjectCursor(err) {
		t.Fatalf("expired cursor err = %v", err)
	}

	fake.cursorErrors = 1
	scanClient := gcsTestClient(t, decl, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep})
	scanCfg, err := GCSConfigFromConnector(*decl)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(t.TempDir())
	scanner := &ObjectScanner{
		Client:             scanClient,
		Store:              store,
		Connector:          "gcs-scan",
		SourceIdentityHash: "id",
		Provider:           "gcs",
		Config:             scanCfg,
		Limits:             client.ConnectorLimits{MaxPages: 10, MaxObjects: 10, MaxBytes: 1000},
	}
	res, err := scanner.Scan(context.Background())
	if err != nil || len(res.Items) != 2 {
		t.Fatalf("scanner restart = %+v err=%v", res, err)
	}
}
