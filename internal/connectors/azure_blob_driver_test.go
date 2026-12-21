package connectors

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func azureTestDeclaration(t *testing.T, fixture, endpoint string, mutate func(*client.Connector)) *client.Connector {
	t.Helper()
	decl := cloneConnector(*objectFixtureDecl(t, fixture))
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

func azureTestCreds(t *testing.T, decl *client.Connector, secretName, secretKey, secretValue string) Credentials {
	t.Helper()
	lookup := secretLookupFromMap(map[string]map[string]string{
		secretName: {secretKey: secretValue},
	})
	creds, _, runErr := ResolveSecrets(*decl, lookup)
	if runErr != nil {
		t.Fatalf("resolve azure credentials: %+v", runErr)
	}
	return creds
}

func azureSASForTest(now time.Time, sp string, expiry time.Time) string {
	vals := url.Values{}
	vals.Set("sv", "2021-12-02")
	vals.Set("ss", "b")
	vals.Set("srt", "sco")
	vals.Set("sp", sp)
	vals.Set("se", expiry.UTC().Format(time.RFC3339))
	vals.Set("sig", "test-sas-signature")
	return vals.Encode()
}

func TestAzureBlobDriverConfigCredentialValidationAndEndpointSafety(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)
	validSAS := azureSASForTest(now, "rl", future)

	decl := azureTestDeclaration(t, "azure_blob/sas-read.yaml", "", nil)
	cfg, err := AzureBlobConfigFromConnector(*decl)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if cfg.Provider != "azure_blob" || cfg.VersioningState != "etag" || cfg.ListingMode != "objects" || cfg.AuthMode != "sas" || cfg.Retry.MaxAttempts != 2 {
		t.Fatalf("cfg = %+v", cfg)
	}
	creds := Credentials{AzureSAS: validSAS}
	c, err := NewAzureBlobClient(cfg, creds, ObjectClientOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("default endpoint client: %v", err)
	}
	if c.host != "analyticsprod.blob.core.windows.net" || c.scheme != "https" {
		t.Fatalf("default endpoint = %s://%s", c.scheme, c.host)
	}

	if _, err := NewAzureBlobClient(cfg, Credentials{}, ObjectClientOptions{Now: func() time.Time { return now }}); objectErrorCode(err) != "credentials_unavailable" {
		t.Fatalf("missing SAS err = %v", err)
	}
	// SAS expiry, permission, and malformed checks fail closed before requests.
	sasCases := []struct {
		name string
		raw  string
		want string
	}{
		{"expired", azureSASForTest(now, "rl", past), "expired"},
		{"missing list permission", azureSASForTest(now, "r", future), "read and list"},
		{"missing read permission", azureSASForTest(now, "l", future), "read and list"},
		{"malformed whitespace", "sv=2021 sig=abc", "malformed"},
		{"embedded URL", "https://blob.example.test?sv=2021&sig=abc", "malformed"},
		{"malformed escape", "sv=2021&sig=%zz", "malformed"},
	}
	for _, tc := range sasCases {
		t.Run("sas-"+tc.name, func(t *testing.T) {
			_, err := NewAzureBlobClient(cfg, Credentials{AzureSAS: tc.raw}, ObjectClientOptions{Now: func() time.Time { return now }})
			if objectErrorCode(err) != "credentials_unavailable" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want credentials_unavailable containing %q", err, tc.want)
			}
		})
	}
	// A leading '?' is accepted and trimmed.
	if _, err := NewAzureBlobClient(cfg, Credentials{AzureSAS: "?" + validSAS}, ObjectClientOptions{Now: func() time.Time { return now }}); err != nil {
		t.Fatalf("leading ? SAS rejected: %v", err)
	}
	sharedCfg := cfg
	sharedCfg.AuthMode = "sharedKey"
	if _, err := NewAzureBlobClient(sharedCfg, Credentials{AzureSharedKey: "not-base64!"}, ObjectClientOptions{}); objectErrorCode(err) != "credentials_unavailable" {
		t.Fatalf("malformed shared key err = %v", err)
	}
	entraCfg := cfg
	entraCfg.AuthMode = "entraServicePrincipal"
	entraCfg.TenantID = "00000000-0000-0000-0000-000000000001"
	entraCfg.ClientID = "00000000-0000-0000-0000-000000000002"
	if _, err := NewAzureBlobClient(entraCfg, Credentials{}, ObjectClientOptions{}); objectErrorCode(err) != "credentials_unavailable" {
		t.Fatalf("missing Entra secret err = %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*client.Connector)
		code   string
	}{
		{"remote plaintext endpoint", func(d *client.Connector) { d.Source.Endpoint = "http://blob.example.test" }, DiagInvalidConnector},
		{"metadata endpoint", func(d *client.Connector) { d.Source.Endpoint = "https://169.254.169.254" }, DiagInvalidConnector},
		{"endpoint userinfo", func(d *client.Connector) { d.Source.Endpoint = "https://user:pass@blob.example.test" }, DiagSecretValue},
		{"endpoint path", func(d *client.Connector) { d.Source.Endpoint = "https://blob.example.test/account" }, DiagInvalidConnector},
		{"invalid account", func(d *client.Connector) { d.Source.Account = "Bad_Account" }, DiagInvalidConnector},
		{"invalid container", func(d *client.Connector) { d.Source.Container = "Bad_Container" }, DiagInvalidConnector},
		{"unsafe prefix", func(d *client.Connector) { d.Source.Prefix = "../inbox/" }, DiagInvalidConnector},
		{"unsupported versioning", func(d *client.Connector) { d.Source.Versioning = "required" }, DiagInvalidConnector},
		{"invalid auth mode", func(d *client.Connector) { d.Source.Auth.Mode = "workloadIdentity" }, DiagInvalidConnector},
		{"missing SAS ref", func(d *client.Connector) { d.Source.Auth.SAS = nil }, DiagInvalidConnector},
		{"entra invalid tenant", func(d *client.Connector) {
			d.Source.Auth = &client.ConnectorSourceAuth{
				Mode:         "entraServicePrincipal",
				TenantID:     "bad",
				ClientID:     "00000000-0000-0000-0000-000000000002",
				ClientSecret: &client.ConnectorSecretRef{SecretRef: "azure-client-secret"},
			}
		}, DiagInvalidConnector},
		{"entra missing client secret", func(d *client.Connector) {
			d.Source.Auth = &client.ConnectorSourceAuth{
				Mode:     "entraServicePrincipal",
				TenantID: "00000000-0000-0000-0000-000000000001",
				ClientID: "00000000-0000-0000-0000-000000000002",
			}
		}, DiagInvalidConnector},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := azureTestDeclaration(t, "azure_blob/sas-read.yaml", "", tc.mutate)
			_, err := AzureBlobConfigFromConnector(*d)
			if err == nil || objectErrorCode(err) != tc.code {
				t.Fatalf("err = %v (code %q), want %q", err, objectErrorCode(err), tc.code)
			}
		})
	}
}

func TestAzureSharedKeySignatureKnownVector(t *testing.T) {
	key := []byte("test-only-shared-key-material")
	decoded := base64.StdEncoding.EncodeToString(key)
	_ = decoded
	req, err := http.NewRequest(http.MethodGet, "https://testacct.blob.core.windows.net/raw-documents?comp=list&maxresults=5000&prefix=inbox%2F&restype=container", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("x-ms-date", "Mon, 21 Dec 2026 10:00:00 GMT")
	req.Header.Set("x-ms-version", "2021-12-02")
	query := url.Values{}
	query.Set("restype", "container")
	query.Set("comp", "list")
	query.Set("prefix", "inbox/")
	query.Set("maxresults", "5000")
	got := azureSharedKeySignature(http.MethodGet, req.Header, "/raw-documents", query, "testacct", key)

	// Independent explicit string-to-sign for the documented 2015-02-21+
	// SharedKey layout (12 header lines, sorted x-ms headers, canonicalized
	// resource with decoded query values sorted by lowercase name).
	var wantInput strings.Builder
	wantInput.WriteString("GET\n")
	wantInput.WriteString(strings.Repeat("\n", 11))
	wantInput.WriteString("x-ms-date:Mon, 21 Dec 2026 10:00:00 GMT\n")
	wantInput.WriteString("x-ms-version:2021-12-02\n")
	wantInput.WriteString("/testacct/raw-documents\ncomp:list\nmaxresults:5000\nprefix:inbox/\nrestype:container")
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(wantInput.String()))
	want := "SharedKey testacct:" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if got != want {
		t.Fatalf("SharedKey mismatch:\n got: %s\nwant: %s\ninput: %q", got, want, wantInput.String())
	}
}

func TestAzureBlobDriverSASListETagConditionalGetAndExpiredCursor(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	fake := newFakeAzureBlob("analyticsprod", "raw-documents")
	fake.authMode = "sas"
	fake.sasSig = "test-sas-signature"
	fake.pageSize = 2
	objA := fake.set("inbox/a.pdf", []byte("alpha"))
	objB := fake.set("inbox/b.json", []byte("beta"))
	objSkip := fake.set("inbox/skip.tmp", []byte("skip"))
	objC := fake.set("inbox/sub/c.pdf", []byte("gamma"))
	srv := newFakeAzureBlobServer(fake)
	defer srv.Close()
	sasValue := "?" + azureSASForTest(now, "rl", now.Add(time.Hour))
	decl := azureTestDeclaration(t, "azure_blob/sas-read.yaml", srv.URL, nil)
	creds := azureTestCreds(t, decl, "azure-sas-read", "sasToken", sasValue)
	cfg, err := AzureBlobConfigFromConnector(*decl)
	if err != nil {
		t.Fatal(err)
	}
	rec := &sleepRecorder{}
	clientIface, err := NewAzureBlobDriver().Open(context.Background(), cfg, creds, ObjectClientOptions{Now: func() time.Time { return now }, Sleep: rec.sleep})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	azureClient := clientIface.(*AzureBlobClient)

	var items []ObjectListItem
	cursor := ""
	pages := 0
	for {
		page, err := azureClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, Cursor: cursor, PageSize: 1000})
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
	if gotA.Key == "" || gotA.VersionID != "" || gotA.ETag != objA.etag || gotA.Size != int64(len("alpha")) || gotA.Checksum != objA.md5 {
		t.Fatalf("item a = %+v fake=%+v", gotA, objA)
	}
	_ = objB
	_ = objSkip
	_ = objC

	reader, err := azureClient.OpenObject(context.Background(), ObjectRef{Key: "inbox/a.pdf", ETag: gotA.ETag, Size: gotA.Size})
	if err != nil {
		t.Fatalf("OpenObject: %v", err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	obs := reader.Observed()
	_ = reader.Close()
	if string(data) != "alpha" || obs.DeclaredSize != 5 || obs.ETag != objA.etag {
		t.Fatalf("data=%q obs=%+v", data, obs)
	}

	// Mutating the blob changes its ETag; conditional If-Match refuses the GET.
	fake.set("inbox/a.pdf", []byte("alpha2"))
	_, err = azureClient.OpenObject(context.Background(), ObjectRef{Key: "inbox/a.pdf", ETag: gotA.ETag, Size: gotA.Size})
	if objectErrorCode(err) != "source_changed" || !objectErrorRetryable(err) {
		t.Fatalf("ETag precondition err = %v retryable=%v", err, objectErrorRetryable(err))
	}
	page, err := azureClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	ref := ObjectRef{Key: "inbox/a.pdf"}
	for _, it := range page.Items {
		if it.Key == "inbox/a.pdf" {
			ref.ETag, ref.Size = it.ETag, it.Size
		}
	}
	fake.mu.Lock()
	fake.getETagOverride = "different-etag"
	fake.mu.Unlock()
	if _, err := azureClient.OpenObject(context.Background(), ref); objectErrorCode(err) != "source_changed" {
		t.Fatalf("response ETag mismatch err = %v", err)
	}
	fake.mu.Lock()
	fake.getETagOverride = ""
	fake.getContentLengthOverride = "999"
	fake.mu.Unlock()
	if _, err := azureClient.OpenObject(context.Background(), ref); objectErrorCode(err) != "source_changed" {
		t.Fatalf("Content-Length mismatch err = %v", err)
	}
	fake.mu.Lock()
	fake.getContentLengthOverride = ""
	fake.mu.Unlock()

	// Append/page blobs are rejected explicitly.
	fake.mu.Lock()
	fake.blobTypes["inbox/skip.tmp"] = "AppendBlob"
	fake.pageSize = 100
	fake.mu.Unlock()
	if _, err := azureClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, PageSize: 1000}); objectErrorCode(err) != "unsupported_blob_type" || objectErrorRetryable(err) {
		t.Fatalf("append blob err = %v", err)
	}
	fake.mu.Lock()
	delete(fake.blobTypes, "inbox/skip.tmp")
	fake.mu.Unlock()

	// Cursor errors surface ExpiredCursor and the scanner restarts once.
	fake.mu.Lock()
	fake.pageSize = 1
	fake.cursorErrors = 1
	fake.mu.Unlock()
	retryWhenExpired := cfg
	retryWhenExpired.Retry.MaxAttempts = 1
	scanClient, err := NewAzureBlobClient(retryWhenExpired, creds, ObjectClientOptions{Now: func() time.Time { return now }, Sleep: rec.sleep})
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(t.TempDir())
	scanner := &ObjectScanner{
		Client:             scanClient,
		Store:              store,
		Connector:          "azure-scan",
		SourceIdentityHash: "id",
		Provider:           "azure_blob",
		Config:             cfg,
		Limits:             client.ConnectorLimits{MaxPages: 20, MaxObjects: 10, MaxBytes: 1000},
	}
	res, err := scanner.Scan(context.Background())
	if err != nil || len(res.Items) != 3 {
		t.Fatalf("azure scanner restart = %+v err=%v", res, err)
	}

	// Cross-origin redirects are refused without forwarding SAS credentials.
	fake.mu.Lock()
	fake.cursorErrors = 0
	fake.pageSize = 100
	fake.redirectTo = "https://other.example.test/raw-documents?restype=container&comp=list"
	fake.mu.Unlock()
	redirClient, err := NewAzureBlobClient(cfg, creds, ObjectClientOptions{Now: func() time.Time { return now }, Sleep: rec.sleep})
	if err != nil {
		t.Fatal(err)
	}
	_, err = redirClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix})
	if objectErrorCode(err) != "source_unreachable" || objectErrorRetryable(err) || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("redirect err = %v", err)
	}
	if strings.Contains(err.Error(), "test-sas-signature") {
		t.Fatalf("redirect error leaked SAS signature: %v", err)
	}
}

func TestAzureBlobDriverSharedKeyAndEntraTokens(t *testing.T) {
	key := []byte("test-only-shared-key-material")
	sharedSecret := base64.StdEncoding.EncodeToString(key)

	t.Run("shared key list and get", func(t *testing.T) {
		fake := newFakeAzureBlob("localacct", "local-documents")
		fake.authMode = "sharedKey"
		fake.sharedKey = key
		obj := fake.set("uploads/a.txt", []byte("alpha"))
		fake.set("uploads/note.md", []byte("ignore-me"))
		srv := newFakeAzureBlobServer(fake)
		defer srv.Close()
		decl := azureTestDeclaration(t, "azure_blob/shared-key-loopback.yaml", srv.URL, nil)
		creds := azureTestCreds(t, decl, "azure-local-key", "accountKey", sharedSecret)
		cfg, err := AzureBlobConfigFromConnector(*decl)
		if err != nil {
			t.Fatal(err)
		}
		clientIface, err := NewAzureBlobDriver().Open(context.Background(), cfg, creds, ObjectClientOptions{Sleep: (&sleepRecorder{}).sleep})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		azureClient := clientIface.(*AzureBlobClient)
		page, err := azureClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, PageSize: 1000})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(page.Items) != 2 || page.Items[0].Key != "uploads/a.txt" || page.Items[0].ETag != obj.etag {
			t.Fatalf("items = %+v", page.Items)
		}
		reader, err := azureClient.OpenObject(context.Background(), ObjectRef{Key: "uploads/a.txt", ETag: obj.etag, Size: objSize(obj.data)})
		if err != nil {
			t.Fatalf("OpenObject: %v", err)
		}
		data, _ := io.ReadAll(reader)
		_ = reader.Close()
		if string(data) != "alpha" {
			t.Fatalf("blob data = %q", data)
		}
		// Wrong auth mode secret fails as auth_failed without retry.
		fake.authMode = "sas"
		fake.sasSig = "wrong"
		noRetry := cfg
		noRetry.Retry.MaxAttempts = 1
		badClient, _ := NewAzureBlobClient(noRetry, creds, ObjectClientOptions{Sleep: (&sleepRecorder{}).sleep})
		if _, err := badClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix}); objectErrorCode(err) != "auth_failed" || objectErrorRetryable(err) {
			t.Fatalf("auth failed err = %v", err)
		}
	})

	t.Run("entra service principal token refresh and errors", func(t *testing.T) {
		fake := newFakeAzureBlob("analyticsprod", "raw-documents")
		fake.authMode = "entra"
		fake.set("contracts/a.pdf", []byte("alpha"))
		srv := newFakeAzureBlobServer(fake)
		defer srv.Close()
		decl := azureTestDeclaration(t, "azure_blob/entra-service-principal.yaml", srv.URL, nil)
		creds := azureTestCreds(t, decl, "azure-client-secret", "clientSecret", "test-client-secret-value")
		cfg, err := AzureBlobConfigFromConnector(*decl)
		if err != nil {
			t.Fatal(err)
		}
		rec := &sleepRecorder{}
		clientIface, err := NewAzureBlobDriver().Open(context.Background(), cfg, creds, ObjectClientOptions{
			TokenEndpoint: srv.URL + "/token",
			Sleep:         rec.sleep,
		})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		azureClient := clientIface.(*AzureBlobClient)
		if len(fake.tokenForms) != 1 {
			t.Fatalf("token forms = %d", len(fake.tokenForms))
		}
		form := fake.tokenForms[0]
		if form.Get("grant_type") != "client_credentials" || form.Get("client_id") != "00000000-0000-0000-0000-000000000002" ||
			form.Get("client_secret") != "test-client-secret-value" || form.Get("scope") != azureDefaultTokenScope {
			t.Fatalf("token form = %v", form)
		}
		page, err := azureClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, PageSize: 1000})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("List = %+v err=%v", page, err)
		}
		// A 401 on a cached token triggers one in-memory refresh and retry.
		fake.mu.Lock()
		fake.rejectOnce = true
		fake.mu.Unlock()
		beforeTokens := len(fake.tokenForms)
		if _, err := azureClient.List(context.Background(), ObjectListRequest{Prefix: cfg.Prefix, PageSize: 1000}); err != nil {
			t.Fatalf("List after 401 refresh: %v", err)
		}
		if len(fake.tokenForms) != beforeTokens+1 || fake.tokenSeq != 2 {
			t.Fatalf("token refresh count: forms=%d seq=%d", len(fake.tokenForms), fake.tokenSeq)
		}

		// Invalid Entra credentials are non-retryable auth_failed; transient
		// token endpoint failures retry within the configured bound.
		fake.mu.Lock()
		fake.tokenStatus = 401
		fake.tokenError = "invalid_client"
		fake.mu.Unlock()
		noRetry := cfg
		noRetry.Retry.MaxAttempts = 1
		if _, err := NewAzureBlobDriver().Open(context.Background(), noRetry, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep}); objectErrorCode(err) != "auth_failed" || objectErrorRetryable(err) {
			t.Fatalf("entra invalid_client err = %v", err)
		}
		fake.mu.Lock()
		fake.tokenStatus = 500
		fake.tokenError = "server_error"
		fake.mu.Unlock()
		if _, err := NewAzureBlobDriver().Open(context.Background(), cfg, creds, ObjectClientOptions{TokenEndpoint: srv.URL + "/token", Sleep: rec.sleep}); objectErrorCode(err) != "source_unreachable" || !objectErrorRetryable(err) {
			t.Fatalf("entra 5xx err = %v", err)
		}
	})
}

func objSize(b []byte) int64 { return int64(len(b)) }
