package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

// Contract fixtures and deterministic in-process fakes for the HTTP API
// polling source connector. No real network, DNS, or credentials are used.

func httpFixtureDecl(t *testing.T, name string) *client.Connector {
	t.Helper()
	decl, rep := ParseFile(filepath.Join("testdata", "http", name))
	if !rep.Valid {
		t.Fatalf("fixture %s invalid: %+v", name, rep.Diagnostics)
	}
	if len(rep.Diagnostics) != 0 {
		t.Fatalf("fixture %s returned diagnostics: %+v", name, rep.Diagnostics)
	}
	return decl
}

type httpRequestRecord struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
}

type httpRequestLog struct {
	mu   sync.Mutex
	reqs []httpRequestRecord
}

func (l *httpRequestLog) add(r *http.Request) httpRequestRecord {
	rec := httpRequestRecord{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.Query(),
		Header: r.Header.Clone(),
	}
	l.mu.Lock()
	l.reqs = append(l.reqs, rec)
	l.mu.Unlock()
	return rec
}

func (l *httpRequestLog) snapshot() []httpRequestRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]httpRequestRecord(nil), l.reqs...)
}

func (l *httpRequestLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.reqs)
}

func httpTestService(state string, secrets map[string]map[string]string, opts HTTPClientOptions) (*Service, *repostore.Store) {
	svc := NewService(state, secretLookupFromMap(secrets))
	repo := repostore.New(state)
	svc.SetRepositoryStore(repo)
	adapter := NewHTTPAdapter(repo, svc.Store())
	adapter.ClientOptions = opts
	svc.RegisterAdapter(adapter)
	return svc, repo
}

func httpTestDecl(endpoint, name string) client.Connector {
	return client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       name,
		Source: client.ConnectorSource{
			Type:              "http",
			URL:               endpoint,
			Method:            "GET",
			AllowInsecureHTTP: true,
			Headers:           map[string]string{"X-Tenant": "acme"},
			Auth: &client.ConnectorHTTPAuth{
				Type:  "bearer",
				Token: &client.ConnectorSecretRef{SecretRef: "http-api-token"},
			},
			Pagination: &client.ConnectorHTTPPagination{
				Mode:        "cursor",
				CursorParam: "page_token",
				SizeParam:   "limit",
				PageSize:    2,
				NextPath:    "meta.nextToken",
			},
			Mapping: &client.ConnectorHTTPMapping{
				ItemsPath:   "data.items",
				IDPath:      "id",
				DeletedPath: "deleted",
				Fields: map[string]string{
					"order_id":   "id",
					"updated_at": "updated_at",
					"amount":     "payload.amount",
				},
			},
			Incremental: &client.ConnectorHTTPIncremental{
				CursorPath:    "updated_at",
				CursorParam:   "since",
				InitialCursor: "2026-01-01T00:00:00Z",
			},
		},
		Target:   client.ConnectorTarget{Repository: "http-raw", Branch: "main", PathPrefix: "http"},
		Schedule: &client.ConnectorSchedule{Mode: "manual"},
		Policy: &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1ms", MaxBackoff: "10ms"},
		},
		Limits: &client.ConnectorLimits{MaxPages: 20, MaxObjects: 100, MaxBytes: 1 << 20},
	}
}

func httpManifestFromCommit(t *testing.T, repo *repostore.Store, commitID, manifestPath string) (HTTPManifest, []byte) {
	t.Helper()
	b, err := repo.GetFile(commitID, manifestPath)
	if err != nil {
		t.Fatalf("read HTTP manifest: %v", err)
	}
	var m HTTPManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode HTTP manifest: %v", err)
	}
	return m, b
}

func TestHTTPContractFixturesConfigurationSecretsAndDiagnostics(t *testing.T) {
	poll := httpFixtureDecl(t, "polling-snapshot.yaml")
	if poll.Name != "http-orders" || poll.Source.Type != "http" {
		t.Fatalf("polling declaration identity = %s/%s", poll.Name, poll.Source.Type)
	}
	if poll.Source.Method != "GET" || poll.Source.URL != "https://api.example.com/v1/orders" ||
		poll.Source.AllowInsecureHTTP || poll.Source.RequestTimeout != "10s" || poll.Source.MaxResponseBytes != 16<<20 {
		t.Fatalf("polling source = %+v", poll.Source)
	}
	if poll.Source.Auth == nil || poll.Source.Auth.Type != "bearer" || poll.Source.Auth.Token == nil || poll.Source.Auth.Token.SecretRef != "http-api-token" {
		t.Fatalf("polling auth = %+v", poll.Source.Auth)
	}
	if poll.Source.Pagination == nil || poll.Source.Pagination.Mode != "cursor" ||
		poll.Source.Pagination.CursorParam != "page_token" || poll.Source.Pagination.SizeParam != "limit" ||
		poll.Source.Pagination.PageSize != 50 || poll.Source.Pagination.NextPath != "meta.nextToken" {
		t.Fatalf("polling pagination = %+v", poll.Source.Pagination)
	}
	if poll.Source.Mapping == nil || poll.Source.Mapping.ItemsPath != "data.items" || poll.Source.Mapping.IDPath != "id" ||
		poll.Source.Mapping.DeletedPath != "deleted" || poll.Source.Mapping.Fields["amount"] != "payload.amount" {
		t.Fatalf("polling mapping = %+v", poll.Source.Mapping)
	}
	if poll.Source.Incremental == nil || poll.Source.Incremental.CursorPath != "updated_at" ||
		poll.Source.Incremental.CursorParam != "updated_since" || poll.Source.Incremental.InitialCursor != "2026-01-01T00:00:00Z" {
		t.Fatalf("polling incremental = %+v", poll.Source.Incremental)
	}
	if poll.Target.Repository != "orders-raw" || poll.Target.Branch != "main" || poll.Target.PathPrefix != "http" {
		t.Fatalf("polling target = %+v", poll.Target)
	}
	if poll.Schedule == nil || poll.Schedule.Mode != "interval" || poll.Schedule.Interval != "5m" || poll.Schedule.Timezone != "UTC" {
		t.Fatalf("polling schedule = %+v", poll.Schedule)
	}
	if poll.Policy == nil || poll.Policy.Timeout != "5m" || poll.Policy.Retry.MaxAttempts != 3 ||
		poll.Policy.Retry.InitialBackoff != "100ms" || poll.Policy.Retry.MaxBackoff != "5s" ||
		poll.Policy.PauseAfterConsecutiveFailures != 3 {
		t.Fatalf("polling policy = %+v", poll.Policy)
	}
	if poll.Limits == nil || poll.Limits.MaxPages != 100 || poll.Limits.MaxObjects != 5000 || poll.Limits.MaxBytes != 64<<20 {
		t.Fatalf("polling limits = %+v", poll.Limits)
	}
	refs := RequiredSecretRefs(*poll)
	if len(refs) != 1 || refs[0].Field != "source.auth.token" || refs[0].SecretName != "http-api-token" || refs[0].Kind != "http-token" {
		t.Fatalf("polling secret refs = %+v", refs)
	}
	if got := SecretNames(*poll); !reflect.DeepEqual(got, []string{"http-api-token"}) {
		t.Fatalf("polling secret names = %v", got)
	}
	cfg, err := HTTPConfigFromConnector(*poll)
	if err != nil {
		t.Fatalf("HTTPConfigFromConnector: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config Validate: %v", err)
	}
	if cfg.Method != "GET" || cfg.RequestTimeout != 10*time.Second || cfg.MaxResponseBytes != 16<<20 ||
		cfg.Pagination.Mode != "cursor" || cfg.Pagination.PageSize != 50 || cfg.Pagination.NextPath != "meta.nextToken" ||
		cfg.Mapping.IDPath != "id" || cfg.Incremental.CursorPath != "updated_at" ||
		cfg.Retry.MaxAttempts != 3 || cfg.Retry.InitialBackoff != 100*time.Millisecond || cfg.Retry.MaxBackoff != 5*time.Second {
		t.Fatalf("polling config = %+v", cfg)
	}
	if !isSHA256Hex(cfg.SourceFingerprint) {
		t.Fatalf("source fingerprint = %q", cfg.SourceFingerprint)
	}

	inc := httpFixtureDecl(t, "incremental.yaml")
	if inc.Source.Method != "POST" || inc.Source.Auth == nil || inc.Source.Auth.Type != "header" ||
		inc.Source.Auth.Header != "X-Api-Key" || inc.Source.Auth.Token == nil || inc.Source.Auth.Token.SecretRef != "events-api-key" {
		t.Fatalf("incremental source = %+v", inc.Source)
	}
	if inc.Source.Pagination == nil || inc.Source.Pagination.Mode != "page" || inc.Source.Pagination.PageSize != 2 ||
		inc.Source.Pagination.SizeParam != "per_page" || inc.Source.Pagination.StartPage != 1 {
		t.Fatalf("incremental pagination = %+v", inc.Source.Pagination)
	}
	if inc.Target.ManifestPath != ".sandman/http-manifest.json" {
		t.Fatalf("incremental manifestPath = %q", inc.Target.ManifestPath)
	}
	refs = RequiredSecretRefs(*inc)
	if len(refs) != 1 || refs[0].Field != "source.auth.token" || refs[0].Kind != "http-token" || refs[0].SecretName != "events-api-key" {
		t.Fatalf("incremental secret refs = %+v", refs)
	}
	incCfg, err := HTTPConfigFromConnector(*inc)
	if err != nil || incCfg.Auth.Type != "header" || incCfg.Auth.Header != "X-Api-Key" ||
		incCfg.Pagination.Mode != "page" || incCfg.Pagination.PageSize != 2 || incCfg.Mapping.IDPath != "event_id" {
		t.Fatalf("incremental config = %+v err=%v", incCfg, err)
	}

	def := httpFixtureDecl(t, "defaults.yaml")
	if def.Source.Method != "GET" || def.Source.RequestTimeout != "30s" || def.Source.MaxResponseBytes != 64<<20 {
		t.Fatalf("default source fields = %+v", def.Source)
	}
	if def.Source.Auth != nil || def.Source.Pagination != nil || def.Source.Mapping != nil || def.Source.Incremental != nil {
		t.Fatalf("default optional source blocks should be nil: %+v", def.Source)
	}
	if def.Policy == nil || def.Policy.Timeout != "30m" || def.Policy.Retry.MaxAttempts != 1 ||
		def.Policy.Retry.InitialBackoff != "1s" || def.Policy.Retry.MaxBackoff != "1m" {
		t.Fatalf("default policy = %+v", def.Policy)
	}
	if def.Limits == nil || def.Limits.MaxPages != 10000 || def.Limits.MaxObjects != 100000 || def.Limits.MaxBytes != 10<<30 {
		t.Fatalf("default limits = %+v", def.Limits)
	}
	defCfg, err := HTTPConfigFromConnector(*def)
	if err != nil {
		t.Fatalf("default config: %v", err)
	}
	if defCfg.Auth.Type != "none" || defCfg.Pagination.Mode != "none" || defCfg.Pagination.PageSize != 100 ||
		defCfg.Pagination.StartPage != 1 || defCfg.Mapping.IDPath != "id" || defCfg.RequestTimeout != 30*time.Second ||
		defCfg.MaxResponseBytes != 64<<20 || defCfg.Retry.MaxAttempts != 1 ||
		defCfg.Retry.InitialBackoff != time.Second || defCfg.Retry.MaxBackoff != time.Minute {
		t.Fatalf("default config = %+v", defCfg)
	}
	if got := RequiredSecretRefs(*def); len(got) != 0 {
		t.Fatalf("default secret refs = %+v", got)
	}

	// Hashes: description changes specHash only; auth secret ref name changes
	// source identity and therefore requires reset.
	spec1, id1, err := Hashes(*poll)
	if err != nil || len(spec1) != 64 || len(id1) != 64 {
		t.Fatalf("polling hashes = %q %q err=%v", spec1, id1, err)
	}
	desc := *poll
	desc.Description = "changed"
	spec2, id2, err := Hashes(desc)
	if err != nil || spec2 == spec1 || id2 != id1 {
		t.Fatalf("description hashes = %q %q err=%v", spec2, id2, err)
	}
	rotated := *poll
	rotated.Source.Auth = &client.ConnectorHTTPAuth{Type: "bearer", Token: &client.ConnectorSecretRef{SecretRef: "http-api-token-rotated"}}
	_, id3, err := Hashes(rotated)
	if err != nil || id3 == id1 {
		t.Fatalf("rotated secret identity = %q err=%v (was %q)", id3, err, id1)
	}

	invalid := []struct {
		file string
		code string
		path string
	}{
		{"inline-token.yaml", DiagSecretValue, "source.auth.token"},
		{"inline-authorization-header.yaml", DiagSecretValue, "source.headers.Authorization"},
		{"missing-url.yaml", DiagInvalidConnector, "source.url"},
		{"remote-http.yaml", DiagInvalidValue, "source.url"},
		{"userinfo-url.yaml", DiagSecretValue, "source.url"},
		{"metadata-url.yaml", DiagInvalidValue, "source.url"},
		{"unknown-field.yaml", DiagUnknownField, "source.bogus"},
		{"cross-source-field.yaml", DiagUnknownField, "source.bucket"},
		{"bad-auth-header.yaml", DiagInvalidValue, "source.auth.header"},
		{"bad-pagination.yaml", DiagInvalidConnector, "source.pagination.nextPath"},
		{"bad-jsonpath.yaml", DiagInvalidValue, "source.mapping.itemsPath"},
		{"manifest-collides.yaml", DiagInvalidValue, "target.manifestPath"},
		{"bad-limits.yaml", DiagInvalidValue, "limits.maxPages"},
		{"bad-method.yaml", DiagInvalidValue, "source.method"},
		{"reserved-header.yaml", DiagInvalidValue, "source.headers.Host"},
	}
	for _, tc := range invalid {
		t.Run(tc.file, func(t *testing.T) {
			decl, rep := ParseFile(filepath.Join("testdata", "http", "invalid", tc.file))
			if rep.Valid {
				t.Fatalf("fixture %s unexpectedly valid: %+v", tc.file, decl)
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("fixture %s diagnostics = %+v, want %s at %s", tc.file, rep.Diagnostics, tc.code, tc.path)
			}
			raw, _ := json.Marshal(rep)
			for _, sentinel := range []string{"literal-token-value", "literal-header-value", "user:secret@"} {
				if strings.Contains(string(raw), sentinel) {
					t.Fatalf("fixture %s diagnostics leaked %q: %s", tc.file, sentinel, raw)
				}
			}
		})
	}
}

type fakeHTTPRecord struct {
	ID      string `json:"id"`
	Updated string `json:"updated_at"`
	Amount  int    `json:"amount"`
	Deleted bool   `json:"deleted"`
}

func fakeHTTPPageJSON(records []fakeHTTPRecord, nextToken string) []byte {
	items := make([]map[string]any, 0, len(records))
	for _, r := range records {
		items = append(items, map[string]any{
			"id":         r.ID,
			"updated_at": r.Updated,
			"payload":    map[string]any{"amount": r.Amount},
			"deleted":    r.Deleted,
		})
	}
	doc := map[string]any{
		"data": map[string]any{"items": items},
		"meta": map[string]any{"nextToken": nextToken},
	}
	b, _ := json.Marshal(doc)
	return b
}

func TestHTTPContractPollingConditionalIncrementalPaginationAndRestart(t *testing.T) {
	const token = "http-api-token-sentinel-8001"
	log := &httpRequestLog{}
	var mu sync.Mutex
	etag := `"v1"`
	lastMod := "Thu, 01 Jan 2026 00:00:00 GMT"
	records := []fakeHTTPRecord{
		{ID: "a", Updated: "2026-01-02T00:00:00Z", Amount: 10},
		{ID: "b", Updated: "2026-01-03T00:00:00Z", Amount: 20},
		{ID: "c", Updated: "2026-01-04T00:00:00Z", Amount: 30},
	}
	setState := func(newETag, newLastMod string, newRecords []fakeHTTPRecord) {
		mu.Lock()
		etag, lastMod, records = newETag, newLastMod, append([]fakeHTTPRecord(nil), newRecords...)
		mu.Unlock()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		mu.Lock()
		curETag, curLastMod := etag, lastMod
		recs := append([]fakeHTTPRecord(nil), records...)
		mu.Unlock()
		if r.URL.Path != "/api/records" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"unauthorized"}`)
			return
		}
		if got := r.Header.Get("X-Tenant"); got != "acme" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("If-None-Match") == curETag && curETag != "" {
			w.Header().Set("ETag", curETag)
			w.Header().Set("Last-Modified", curLastMod)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", curETag)
		w.Header().Set("Last-Modified", curLastMod)
		limit := 2
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := fmt.Sscanf(v, "%d", &limit); err != nil || n != 1 || limit < 1 {
				limit = 2
			}
		}
		offset := 0
		switch r.URL.Query().Get("page_token") {
		case "":
			offset = 0
		case "p2":
			offset = 2
		case "p3":
			offset = 4
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		end := offset + limit
		if end > len(recs) {
			end = len(recs)
		}
		var page []fakeHTTPRecord
		if offset < len(recs) {
			page = recs[offset:end]
		}
		next := ""
		if end < len(recs) {
			next = fmt.Sprintf("p%d", end/limit+1)
		}
		_, _ = w.Write(fakeHTTPPageJSON(page, next))
	}))
	defer srv.Close()

	state := t.TempDir()
	secrets := map[string]map[string]string{"http-api-token": {"token": token}}
	sleep := &sleepRecorder{}
	svc, repo := httpTestService(state, secrets, HTTPClientOptions{Sleep: sleep.sleep})
	decl := httpTestDecl(srv.URL+"/api/records", "http-orders")
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create connector: %v", err)
	}
	st, err := svc.Status("http-orders")
	if err != nil || len(st.Warnings) == 0 || !strings.Contains(strings.Join(st.Warnings, " "), "allowInsecureHttp") {
		t.Fatalf("status warnings = %+v err=%v", st, err)
	}

	run1, err := svc.Run(context.Background(), "http-orders", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" {
		t.Fatalf("run1 = %+v err=%v", run1, err)
	}
	if run1.Counts.Listed != 3 || run1.Counts.Added != 3 || run1.Counts.Files != 3 || run1.Counts.Rows != 3 {
		t.Fatalf("run1 counts = %+v", run1.Counts)
	}
	reqs := log.snapshot()
	if len(reqs) != 2 {
		t.Fatalf("run1 requests = %d, want 2", len(reqs))
	}
	if reqs[0].Query.Get("since") != "2026-01-01T00:00:00Z" || reqs[0].Query.Get("limit") != "2" || reqs[0].Query.Get("page_token") != "" {
		t.Fatalf("run1 page1 query = %v", reqs[0].Query)
	}
	if reqs[1].Query.Get("page_token") != "p2" || reqs[1].Query.Get("since") != "2026-01-01T00:00:00Z" || reqs[1].Query.Get("limit") != "2" {
		t.Fatalf("run1 page2 query = %v", reqs[1].Query)
	}
	if reqs[0].Method != "GET" || reqs[0].Header.Get("Authorization") != "Bearer "+token || reqs[0].Header.Get("X-Tenant") != "acme" {
		t.Fatalf("run1 headers = %+v method=%s", reqs[0].Header, reqs[0].Method)
	}
	if reqs[0].Header.Get("If-None-Match") != "" || reqs[0].Header.Get("If-Modified-Since") != "" {
		t.Fatalf("first run sent conditional headers: %+v", reqs[0].Header)
	}

	wantA := `{"amount":10,"order_id":"a","updated_at":"2026-01-02T00:00:00Z"}`
	if got, err := repo.GetFile(run1.TargetCommit, "http/a.json"); err != nil || string(got) != wantA {
		t.Fatalf("a.json = %q err=%v, want %s", got, err, wantA)
	}
	if _, err := repo.GetFile(run1.TargetCommit, "http/b.json"); err != nil {
		t.Fatalf("b.json missing: %v", err)
	}
	if _, err := repo.GetFile(run1.TargetCommit, "http/c.json"); err != nil {
		t.Fatalf("c.json missing: %v", err)
	}
	manifest1, _ := httpManifestFromCommit(t, repo, run1.TargetCommit, ".sandman/connector-manifest.json")
	if manifest1.Provider != "http" || len(manifest1.Items) != 3 || manifest1.Items[0].ID != "a" ||
		manifest1.Items[1].ID != "b" || manifest1.Items[2].ID != "c" || manifest1.TotalBytes != int64(len(wantA))*3 {
		t.Fatalf("manifest1 = %+v", manifest1)
	}
	for _, it := range manifest1.Items {
		data, _ := repo.GetFile(run1.TargetCommit, "http/"+it.Path)
		sum := sha256.Sum256(data)
		if it.SHA256 != hex.EncodeToString(sum[:]) || it.Size != int64(len(data)) {
			t.Fatalf("manifest item digest mismatch: %+v", it)
		}
	}
	cp1, err := svc.Store().loadCheckpoint("http-orders")
	if err != nil || cp1 == nil {
		t.Fatalf("checkpoint after run1 = %+v err=%v", cp1, err)
	}
	if cp1.SourceCheckpoint["etag"] != `"v1"` || cp1.SourceCheckpoint["lastModified"] != lastMod ||
		cp1.SourceCheckpoint["cursor"] != "2026-01-04T00:00:00Z" ||
		cp1.SourceCheckpoint["provider"] != "http" || cp1.CommittedHead != run1.TargetCommit {
		t.Fatalf("checkpoint1 source data = %+v head=%q", cp1.SourceCheckpoint, cp1.CommittedHead)
	}
	st, err = svc.Status("http-orders")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != run1.TargetCommit ||
		len(st.Secrets) != 1 || !st.Secrets[0].Resolved || st.Checkpoint.CursorMetadata["provider"] != "string" ||
		st.Checkpoint.CursorMetadata["cursor"] != "timestamp" {
		t.Fatalf("status after run1 = %+v err=%v", st, err)
	}
	rawStatus, _ := json.Marshal(st)
	if strings.Contains(string(rawStatus), token) {
		t.Fatalf("status leaked token: %s", rawStatus)
	}

	// Run 2: conditional request returns 304, no commit, checkpoint unchanged.
	beforeReqs := log.count()
	run2, err := svc.Run(context.Background(), "http-orders", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" {
		t.Fatalf("run2 = %+v err=%v", run2, err)
	}
	if run2.Counts.Unchanged != 3 || run2.Counts.Added != 0 || run2.Counts.Deleted != 0 {
		t.Fatalf("run2 counts = %+v", run2.Counts)
	}
	reqs = log.snapshot()
	if len(reqs) != beforeReqs+1 {
		t.Fatalf("run2 requests = %d, want 1 new", len(reqs)-beforeReqs)
	}
	cond := reqs[len(reqs)-1]
	if cond.Header.Get("If-None-Match") != `"v1"` || cond.Header.Get("If-Modified-Since") != lastMod {
		t.Fatalf("run2 conditional headers = %+v", cond.Header)
	}
	if head, err := repo.BranchHead("http-raw", "main"); err != nil || head != run1.TargetCommit {
		t.Fatalf("branch head after 304 = %q err=%v", head, err)
	}

	// Run 3: incremental changed response with one deletion and one new record.
	setState(`"v2"`, "Fri, 02 Jan 2026 00:00:00 GMT", []fakeHTTPRecord{
		{ID: "a", Updated: "2026-01-05T00:00:00Z", Deleted: true},
		{ID: "d", Updated: "2026-01-06T00:00:00Z", Amount: 40},
	})
	beforeReqs = log.count()
	run3, err := svc.Run(context.Background(), "http-orders", client.ConnectorRunRequest{})
	if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" {
		t.Fatalf("run3 = %+v err=%v", run3, err)
	}
	if run3.Counts.Added != 1 || run3.Counts.Deleted != 1 || run3.Counts.Modified != 0 || run3.Counts.Rows != 3 {
		t.Fatalf("run3 counts = %+v", run3.Counts)
	}
	reqs = log.snapshot()
	if len(reqs) != beforeReqs+1 {
		t.Fatalf("run3 requests = %d, want 1 new", len(reqs)-beforeReqs)
	}
	if q := reqs[len(reqs)-1].Query; q.Get("since") != "2026-01-04T00:00:00Z" {
		t.Fatalf("run3 incremental query = %v", q)
	}
	if _, err := repo.GetFile(run3.TargetCommit, "http/a.json"); !errors.Is(err, repostore.ErrNotFound) {
		t.Fatalf("deleted a.json still present: %v", err)
	}
	if got, err := repo.GetFile(run3.TargetCommit, "http/b.json"); err != nil || !strings.Contains(string(got), `"order_id":"b"`) {
		t.Fatalf("retained b.json = %q err=%v", got, err)
	}
	if got, err := repo.GetFile(run3.TargetCommit, "http/d.json"); err != nil || !strings.Contains(string(got), `"order_id":"d"`) {
		t.Fatalf("new d.json = %q err=%v", got, err)
	}
	manifest3, _ := httpManifestFromCommit(t, repo, run3.TargetCommit, ".sandman/connector-manifest.json")
	if len(manifest3.Items) != 3 {
		t.Fatalf("manifest3 = %+v", manifest3)
	}
	var ids []string
	for _, it := range manifest3.Items {
		ids = append(ids, it.ID)
	}
	if !reflect.DeepEqual(ids, []string{"b", "c", "d"}) {
		t.Fatalf("manifest3 ids = %v, want [b c d]", ids)
	}
	cp3, err := svc.Store().loadCheckpoint("http-orders")
	if err != nil || cp3 == nil || cp3.SourceCheckpoint["etag"] != `"v2"` ||
		cp3.SourceCheckpoint["cursor"] != "2026-01-06T00:00:00Z" || cp3.CommittedHead != run3.TargetCommit {
		t.Fatalf("checkpoint3 = %+v err=%v", cp3, err)
	}

	// Run 4: restart over the same durable state keeps the checkpoint and
	// sends the conditional validator recovered from disk.
	svc2, repo2 := httpTestService(state, secrets, HTTPClientOptions{Sleep: (&sleepRecorder{}).sleep})
	beforeReqs = log.count()
	run4, err := svc2.Run(context.Background(), "http-orders", client.ConnectorRunRequest{})
	if err != nil || run4.State != "succeeded" || run4.TargetCommit != "" {
		t.Fatalf("run4 after restart = %+v err=%v", run4, err)
	}
	reqs = log.snapshot()
	if len(reqs) != beforeReqs+1 || reqs[len(reqs)-1].Header.Get("If-None-Match") != `"v2"` {
		t.Fatalf("post-restart request = %+v", reqs[len(reqs)-1])
	}
	if head, err := repo2.BranchHead("http-raw", "main"); err != nil || head != run3.TargetCommit {
		t.Fatalf("branch head after restart = %q err=%v", head, err)
	}
	if len(sleep.recorded()) != 0 {
		t.Fatalf("unexpected retry sleeps: %v", sleep.recorded())
	}
}

func TestHTTPContractPaginationResumeAndCheckpointRecovery(t *testing.T) {
	const token = "http-api-token-sentinel-8002"
	log := &httpRequestLog{}
	var mu sync.Mutex
	failP2 := true
	records := []fakeHTTPRecord{
		{ID: "r1", Updated: "2026-02-01T00:00:00Z", Amount: 1},
		{ID: "r2", Updated: "2026-02-02T00:00:00Z", Amount: 2},
		{ID: "r3", Updated: "2026-02-03T00:00:00Z", Amount: 3},
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tokenParam := r.URL.Query().Get("page_token")
		mu.Lock()
		fail := failP2
		mu.Unlock()
		if tokenParam == "p2" && fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch tokenParam {
		case "":
			_, _ = w.Write(fakeHTTPPageJSON([]fakeHTTPRecord{records[0]}, "p2"))
		case "p2":
			_, _ = w.Write(fakeHTTPPageJSON([]fakeHTTPRecord{records[1]}, "p3"))
		case "p3":
			_, _ = w.Write(fakeHTTPPageJSON([]fakeHTTPRecord{records[2]}, ""))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()
	state := t.TempDir()
	secrets := map[string]map[string]string{"http-api-token": {"token": token}}
	svc, repo := httpTestService(state, secrets, HTTPClientOptions{Sleep: (&sleepRecorder{}).sleep})
	decl := httpTestDecl(srv.URL+"/api/records", "http-resume")
	decl.Source.Pagination.PageSize = 1
	if _, err := svc.Create(decl); err != nil {
		t.Fatal(err)
	}
	run1, err := svc.Run(context.Background(), "http-resume", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	if run1.State != "failed" || run1.Error == nil || run1.Error.Code != "source_unreachable" || !run1.Error.Retryable {
		t.Fatalf("run1 failure = %+v", run1)
	}
	if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
		t.Fatalf("branch head after failed pagination = %v", err)
	}
	cp, err := svc.Store().loadCheckpoint("http-resume")
	if err != nil || cp != nil {
		t.Fatalf("checkpoint after failed pagination = %+v err=%v", cp, err)
	}
	progress := svc.Store().loadHTTPScanProgress("http-resume")
	if progress == nil || progress.Position.Cursor != "p2" || len(progress.Records) != 1 {
		t.Fatalf("scan progress after page2 failure = %+v", progress)
	}
	mu.Lock()
	failP2 = false
	mu.Unlock()
	before := log.count()
	run2, err := svc.Run(context.Background(), "http-resume", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
		t.Fatalf("run2 resumed = %+v err=%v", run2, err)
	}
	if run2.Counts.Added != 3 || run2.Counts.Rows != 3 {
		t.Fatalf("resumed counts = %+v", run2.Counts)
	}
	reqs := log.snapshot()[before:]
	if len(reqs) != 2 {
		t.Fatalf("resumed requests = %d, want 2 (p2,p3)", len(reqs))
	}
	if reqs[0].Query.Get("page_token") != "p2" || reqs[1].Query.Get("page_token") != "p3" {
		t.Fatalf("resume page tokens = %q, %q", reqs[0].Query.Get("page_token"), reqs[1].Query.Get("page_token"))
	}
	if progress := svc.Store().loadHTTPScanProgress("http-resume"); progress != nil {
		t.Fatalf("scan progress left after success: %+v", progress)
	}
	if got, err := repo.GetFile(run2.TargetCommit, "http/r3.json"); err != nil || !strings.Contains(string(got), `"order_id":"r3"`) {
		t.Fatalf("r3.json = %q err=%v", got, err)
	}

	// Pending-journal recovery: simulate an adapter commit that finished but
	// whose control-plane checkpoint write did not happen before restart.
	state2 := t.TempDir()
	srv2 := httptest.NewServer(handler)
	defer srv2.Close()
	svc2, repo2 := httpTestService(state2, secrets, HTTPClientOptions{Sleep: (&sleepRecorder{}).sleep})
	decl2 := httpTestDecl(srv2.URL+"/api/records", "http-recover")
	decl2.Source.Incremental = nil
	decl2.Source.Pagination.PageSize = 1
	if _, err := svc2.Create(decl2); err != nil {
		t.Fatal(err)
	}
	info, err := svc2.Inspect("http-recover")
	if err != nil {
		t.Fatal(err)
	}
	runID := "run-crash-recover-1"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := svc2.Store().saveRun(&client.ConnectorRun{
		SchemaVersion:      client.ConnectorSchemaVersion,
		RunID:              runID,
		Connector:          "http-recover",
		Trigger:            "manual",
		DefinitionVersion:  info.Version,
		SpecHash:           info.SpecHash,
		SourceIdentityHash: info.SourceIdentityHash,
		State:              "committing",
		CreatedAt:          now,
		UpdatedAt:          now,
	}); err != nil {
		t.Fatal(err)
	}
	httpCreds := Credentials{HTTPToken: token}
	adapter := NewHTTPAdapter(repo2, svc2.Store())
	res, err := adapter.Sync(context.Background(), SyncRequest{
		Connector:          decl2,
		DefinitionVersion:  info.Version,
		SpecHash:           info.SpecHash,
		SourceIdentityHash: info.SourceIdentityHash,
		RunID:              runID,
		Credentials:        httpCreds,
	})
	if err != nil {
		t.Fatalf("adapter sync for recovery: %v", err)
	}
	if cpBefore, err := svc2.Store().loadCheckpoint("http-recover"); err != nil || cpBefore != nil {
		t.Fatalf("checkpoint before recovery = %+v err=%v", cpBefore, err)
	}
	// Reset state by constructing a fresh Service over the same state dir;
	// NewService runs startup recovery.
	svc3, repo3 := httpTestService(state2, secrets, HTTPClientOptions{Sleep: (&sleepRecorder{}).sleep})
	cp, err = svc3.Store().loadCheckpoint("http-recover")
	if err != nil || cp == nil || cp.CommittedHead != res.TargetCommit || cp.CommittedManifestDigest != res.CommittedManifestDigest {
		t.Fatalf("recovered checkpoint = %+v err=%v", cp, err)
	}
	rec, err := svc3.RunRecord("http-recover", runID)
	if err != nil || rec.State != "succeeded" || rec.TargetCommit != res.TargetCommit {
		t.Fatalf("recovered run = %+v err=%v", rec, err)
	}
	if _, err := os.Stat(svc3.Store().pendingResultPath("http-recover", runID)); !os.IsNotExist(err) {
		t.Fatalf("pending journal remains after recovery: %v", err)
	}
	if head, err := repo3.BranchHead("http-raw", "main"); err != nil || head != res.TargetCommit {
		t.Fatalf("branch head after recovery = %q err=%v", head, err)
	}

	// Stale active run without pending journal settles failed/interrupted.
	state3 := t.TempDir()
	svc4, _ := httpTestService(state3, secrets, HTTPClientOptions{})
	if _, err := svc4.Create(decl2); err != nil {
		t.Fatal(err)
	}
	if err := svc4.Store().saveRun(&client.ConnectorRun{
		SchemaVersion: client.ConnectorSchemaVersion,
		RunID:         "run-stale-1",
		Connector:     "http-recover",
		State:         "staging",
		LeaseOwner:    "daemon",
		CreatedAt:     now,
		UpdatedAt:     now,
	}); err != nil {
		t.Fatal(err)
	}
	svc5, _ := httpTestService(state3, secrets, HTTPClientOptions{})
	stale, err := svc5.RunRecord("http-recover", "run-stale-1")
	if err != nil || stale.State != "failed" || stale.Error == nil || stale.Error.Code != "interrupted" {
		t.Fatalf("stale run = %+v err=%v", stale, err)
	}
}

func TestHTTPContractAuthTypesRedactionRetriesAndFailures(t *testing.T) {
	t.Run("bearer basic header auth and redaction", func(t *testing.T) {
		type observedAuth struct {
			Authorization string
			APIKey        string
			Username      string
			Password      string
		}
		var mu sync.Mutex
		var observed []observedAuth
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, pass, ok := r.BasicAuth()
			mu.Lock()
			observed = append(observed, observedAuth{
				Authorization: r.Header.Get("Authorization"),
				APIKey:        r.Header.Get("X-Api-Key"),
				Username:      user,
				Password:      pass,
			})
			mu.Unlock()
			if !ok && r.Header.Get("Authorization") != "Bearer "+tokenSentinel() && r.Header.Get("X-Api-Key") != apiKeySentinel() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"one","updated_at":"2026-03-01T00:00:00Z"}]`))
		}))
		defer srv.Close()
		token := tokenSentinel()
		apiKey := apiKeySentinel()
		password := passwordSentinel()

		cases := []struct {
			name   string
			auth   *client.ConnectorHTTPAuth
			secret map[string]map[string]string
			check  func(observedAuth) bool
		}{
			{
				name:   "bearer",
				auth:   &client.ConnectorHTTPAuth{Type: "bearer", Token: &client.ConnectorSecretRef{SecretRef: "tok"}},
				secret: map[string]map[string]string{"tok": {"token": token}},
				check:  func(o observedAuth) bool { return o.Authorization == "Bearer "+token },
			},
			{
				name: "basic",
				auth: &client.ConnectorHTTPAuth{
					Type:     "basic",
					Username: "api-user",
					Password: &client.ConnectorSecretRef{SecretRef: "pw"},
				},
				secret: map[string]map[string]string{"pw": {"password": password}},
				check: func(o observedAuth) bool {
					return o.Username == "api-user" && o.Password == password && o.Authorization == "Basic "+base64.StdEncoding.EncodeToString([]byte("api-user:"+password))
				},
			},
			{
				name:   "header",
				auth:   &client.ConnectorHTTPAuth{Type: "header", Header: "X-Api-Key", Token: &client.ConnectorSecretRef{SecretRef: "key"}},
				secret: map[string]map[string]string{"key": {"apiKey": apiKey}},
				check:  func(o observedAuth) bool { return o.APIKey == apiKey },
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				state := t.TempDir()
				svc, _ := httpTestService(state, tc.secret, HTTPClientOptions{})
				decl := httpTestDecl(srv.URL+"/api/auth", "http-auth-"+tc.name)
				decl.Source.Auth = tc.auth
				decl.Source.Pagination = nil
				decl.Source.Mapping = &client.ConnectorHTTPMapping{ItemsPath: "", IDPath: "id"}
				decl.Source.Incremental = nil
				if _, err := svc.Create(decl); err != nil {
					t.Fatal(err)
				}
				run, err := svc.Run(context.Background(), "http-auth-"+tc.name, client.ConnectorRunRequest{})
				if err != nil || run.State != "succeeded" {
					t.Fatalf("auth run = %+v err=%v", run, err)
				}
				mu.Lock()
				last := observed[len(observed)-1]
				mu.Unlock()
				if !tc.check(last) {
					t.Fatalf("observed auth = %+v", last)
				}
				raw, _ := json.Marshal(run)
				for _, sentinel := range []string{token, apiKey, password} {
					if sentinel != "" && strings.Contains(string(raw), sentinel) {
						t.Fatalf("run leaked secret %q: %s", sentinel, raw)
					}
				}
			})
		}
	})

	t.Run("missing secret fails closed before request and 401 redacts", func(t *testing.T) {
		log := &httpRequestLog{}
		const expectedToken = "http-token-sentinel-8003"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprintf(w, `{"error":"denied %s RESPONSE-BODY-SENTINEL"}`, r.Header.Get("Authorization"))
		}))
		defer srv.Close()
		state := t.TempDir()
		svc, _ := httpTestService(state, map[string]map[string]string{}, HTTPClientOptions{})
		decl := httpTestDecl(srv.URL+"/api/items", "http-missing")
		decl.Source.Pagination = nil
		decl.Source.Mapping = &client.ConnectorHTTPMapping{IDPath: "id"}
		decl.Source.Incremental = nil
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		st, err := svc.Status("http-missing")
		if err != nil || st.State != "blocked" || len(st.Secrets) != 1 || st.Secrets[0].Resolved || st.Secrets[0].Outcome != "secret_missing" {
			t.Fatalf("status missing secret = %+v err=%v", st, err)
		}
		run, err := svc.Run(context.Background(), "http-missing", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "secret_missing" || run.Error.Retryable {
			t.Fatalf("missing secret run = %+v err=%v", run, err)
		}
		if log.count() != 0 {
			t.Fatalf("missing secret made %d requests", log.count())
		}

		state2 := t.TempDir()
		wrong := "http_" + "wrong_SENTINEL_8004"
		svc2, repo2 := httpTestService(state2, map[string]map[string]string{"http-api-token": {"token": wrong}}, HTTPClientOptions{Sleep: (&sleepRecorder{}).sleep})
		decl2 := httpTestDecl(srv.URL+"/api/items", "http-unauthorized")
		decl2.Source.Pagination = nil
		decl2.Source.Mapping = &client.ConnectorHTTPMapping{IDPath: "id"}
		decl2.Source.Incremental = nil
		decl2.Policy.Retry.MaxAttempts = 3
		if _, err := svc2.Create(decl2); err != nil {
			t.Fatal(err)
		}
		logBefore := log.count()
		run2, err := svc2.Run(context.Background(), "http-unauthorized", client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "auth_failed" || run2.Error.Retryable {
			t.Fatalf("unauthorized run = %+v err=%v", run2, err)
		}
		if log.count() != logBefore+1 {
			t.Fatalf("auth failure requests = %d, want 1", log.count()-logBefore)
		}
		for _, sentinel := range []string{wrong, "RESPONSE-BODY-SENTINEL", expectedToken} {
			if strings.Contains(run2.Error.Message, sentinel) {
				t.Fatalf("auth error leaked %q: %s", sentinel, run2.Error.Message)
			}
		}
		st, _ = svc2.Status("http-unauthorized")
		raw, _ := json.Marshal(st)
		for _, sentinel := range []string{wrong, "RESPONSE-BODY-SENTINEL"} {
			if strings.Contains(string(raw), sentinel) {
				t.Fatalf("status leaked %q: %s", sentinel, raw)
			}
		}
		if cp, err := svc2.Store().loadCheckpoint("http-unauthorized"); err != nil || cp != nil {
			t.Fatalf("checkpoint after 401 = %+v err=%v", cp, err)
		}
		if _, err := repo2.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after 401 err = %v", err)
		}
	})

	t.Run("retry backoff rate limit and retry-after", func(t *testing.T) {
		const token = "http-api-token-sentinel-8005"
		var mu sync.Mutex
		calls := 0
		mode := "503"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calls++
			n := calls
			cur := mode
			mu.Unlock()
			if cur == "503" && n <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if cur == "429" && n == 1 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"ok"}]`))
		}))
		defer srv.Close()
		state := t.TempDir()
		sleep := &sleepRecorder{}
		svc, _ := httpTestService(state, map[string]map[string]string{"http-api-token": {"token": token}}, HTTPClientOptions{Sleep: sleep.sleep})
		decl := httpTestDecl(srv.URL+"/api/retry", "http-retry")
		decl.Source.Pagination = nil
		decl.Source.Mapping = &client.ConnectorHTTPMapping{IDPath: "id"}
		decl.Source.Incremental = nil
		decl.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "500ms"}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-retry", client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.TargetCommit == "" {
			t.Fatalf("retry run = %+v err=%v", run, err)
		}
		if got := sleep.recorded(); !reflect.DeepEqual(got, []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}) {
			t.Fatalf("503 retry delays = %v", got)
		}

		// 429 honors Retry-After capped by policy.retry.maxBackoff.
		mu.Lock()
		calls = 0
		mode = "429"
		mu.Unlock()
		state2 := t.TempDir()
		sleep2 := &sleepRecorder{}
		svc2, _ := httpTestService(state2, map[string]map[string]string{"http-api-token": {"token": token}}, HTTPClientOptions{Sleep: sleep2.sleep})
		decl2 := httpTestDecl(srv.URL+"/api/retry", "http-ratelimit")
		decl2.Source.Pagination = nil
		decl2.Source.Mapping = &client.ConnectorHTTPMapping{IDPath: "id"}
		decl2.Source.Incremental = nil
		decl2.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: "500ms"}
		if _, err := svc2.Create(decl2); err != nil {
			t.Fatal(err)
		}
		run2, err := svc2.Run(context.Background(), "http-ratelimit", client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" {
			t.Fatalf("rate-limit run = %+v err=%v", run2, err)
		}
		if got := sleep2.recorded(); !reflect.DeepEqual(got, []time.Duration{500 * time.Millisecond}) {
			t.Fatalf("429 retry-after delay = %v, want 500ms cap", got)
		}
	})

	t.Run("rate limited exhausted, malformed, timeout, 404, redirect refusal", func(t *testing.T) {
		const token = "http-api-token-sentinel-8006"
		secrets := map[string]map[string]string{"http-api-token": {"token": token}}
		newDecl := func(endpoint, name string) client.Connector {
			d := httpTestDecl(endpoint, name)
			d.Source.Pagination = nil
			d.Source.Mapping = &client.ConnectorHTTPMapping{IDPath: "id"}
			d.Source.Incremental = nil
			return d
		}
		t.Run("rate_limited exhausted", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer srv.Close()
			sleep := &sleepRecorder{}
			svc, _ := httpTestService(t.TempDir(), secrets, HTTPClientOptions{Sleep: sleep.sleep})
			decl := newDecl(srv.URL, "http-429")
			decl.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: "100ms"}
			if _, err := svc.Create(decl); err != nil {
				t.Fatal(err)
			}
			run, err := svc.Run(context.Background(), "http-429", client.ConnectorRunRequest{})
			if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "rate_limited" || !run.Error.Retryable {
				t.Fatalf("429 exhausted run = %+v err=%v", run, err)
			}
			if len(sleep.recorded()) != 1 {
				t.Fatalf("429 delays = %v", sleep.recorded())
			}
		})
		t.Run("malformed json source_inconsistent", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{not-json`)
			}))
			defer srv.Close()
			svc, _ := httpTestService(t.TempDir(), secrets, HTTPClientOptions{})
			if _, err := svc.Create(newDecl(srv.URL, "http-malformed")); err != nil {
				t.Fatal(err)
			}
			run, err := svc.Run(context.Background(), "http-malformed", client.ConnectorRunRequest{})
			if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_inconsistent" || !run.Error.Retryable {
				t.Fatalf("malformed run = %+v err=%v", run, err)
			}
		})
		t.Run("timeout classification", func(t *testing.T) {
			svc, _ := httpTestService(t.TempDir(), secrets, HTTPClientOptions{
				HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return nil, context.DeadlineExceeded
				})},
			})
			decl := newDecl("https://api.example.com/items", "http-timeout")
			decl.Source.AllowInsecureHTTP = false
			if _, err := svc.Create(decl); err != nil {
				t.Fatal(err)
			}
			run, err := svc.Run(context.Background(), "http-timeout", client.ConnectorRunRequest{})
			if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_timeout" || !run.Error.Retryable {
				t.Fatalf("timeout run = %+v err=%v", run, err)
			}
		})
		t.Run("404 invalid_connector non-retryable", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.NotFound(w, r)
			}))
			defer srv.Close()
			svc, _ := httpTestService(t.TempDir(), secrets, HTTPClientOptions{Sleep: (&sleepRecorder{}).sleep})
			decl := newDecl(srv.URL, "http-404")
			decl.Policy.Retry.MaxAttempts = 3
			if _, err := svc.Create(decl); err != nil {
				t.Fatal(err)
			}
			run, err := svc.Run(context.Background(), "http-404", client.ConnectorRunRequest{})
			if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != DiagInvalidConnector || run.Error.Retryable {
				t.Fatalf("404 run = %+v err=%v", run, err)
			}
		})
		t.Run("cross-origin redirect refused without leaking auth", func(t *testing.T) {
			targetLog := &httpRequestLog{}
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetLog.add(r)
				_, _ = io.WriteString(w, `[]`)
			}))
			defer target.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/moved", http.StatusFound)
			}))
			defer srv.Close()
			svc, _ := httpTestService(t.TempDir(), secrets, HTTPClientOptions{})
			if _, err := svc.Create(newDecl(srv.URL, "http-redirect")); err != nil {
				t.Fatal(err)
			}
			run, err := svc.Run(context.Background(), "http-redirect", client.ConnectorRunRequest{})
			if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_unreachable" || run.Error.Retryable {
				t.Fatalf("redirect run = %+v err=%v", run, err)
			}
			if targetLog.count() != 0 {
				t.Fatalf("cross-origin redirect reached target %d times", targetLog.count())
			}
			if strings.Contains(run.Error.Message, token) {
				t.Fatalf("redirect error leaked token: %s", run.Error.Message)
			}
		})
	})
}

func TestHTTPContractLimitsTargetConflictsIdempotencyAndReset(t *testing.T) {
	const token = "http-api-token-sentinel-8007"
	secrets := map[string]map[string]string{"http-api-token": {"token": token}}
	recordJSON := func(ids ...string) []byte {
		items := make([]map[string]any, 0, len(ids))
		for i, id := range ids {
			items = append(items, map[string]any{"id": id, "updated_at": fmt.Sprintf("2026-04-%02dT00:00:00Z", i+1)})
		}
		b, _ := json.Marshal(items)
		return b
	}
	newDecl := func(endpoint, name string) client.Connector {
		d := httpTestDecl(endpoint, name)
		d.Source.Pagination = nil
		d.Source.Mapping = &client.ConnectorHTTPMapping{IDPath: "id"}
		d.Source.Incremental = nil
		return d
	}

	t.Run("bounds exceeded leaves checkpoint and progress unchanged", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(recordJSON("one", "two"))
		}))
		defer srv.Close()
		state := t.TempDir()
		svc, repo := httpTestService(state, secrets, HTTPClientOptions{})
		decl := newDecl(srv.URL, "http-bounds")
		decl.Limits = &client.ConnectorLimits{MaxPages: 10, MaxObjects: 1, MaxBytes: 1 << 20}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-bounds", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "bounds_exceeded" || run.Error.Retryable {
			t.Fatalf("maxObjects run = %+v err=%v", run, err)
		}
		if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after bounds = %v", err)
		}
		if cp, err := svc.Store().loadCheckpoint("http-bounds"); err != nil || cp != nil {
			t.Fatalf("checkpoint after bounds = %+v err=%v", cp, err)
		}

		state2 := t.TempDir()
		svc2, _ := httpTestService(state2, secrets, HTTPClientOptions{})
		decl2 := newDecl(srv.URL, "http-bytes")
		decl2.Source.MaxResponseBytes = 8
		if _, err := svc2.Create(decl2); err != nil {
			t.Fatal(err)
		}
		run2, err := svc2.Run(context.Background(), "http-bytes", client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "bounds_exceeded" || run2.Error.Retryable {
			t.Fatalf("maxResponseBytes run = %+v err=%v", run2, err)
		}

		// maxPages with pagination clears resumable progress on bounds failure.
		state3 := t.TempDir()
		pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("page_token") == "" {
				_, _ = w.Write(fakeHTTPPageJSON([]fakeHTTPRecord{{ID: "p1", Updated: "2026-04-01T00:00:00Z"}}, "p2"))
				return
			}
			_, _ = w.Write(fakeHTTPPageJSON([]fakeHTTPRecord{{ID: "p2", Updated: "2026-04-02T00:00:00Z"}}, ""))
		}))
		defer pageSrv.Close()
		svc3, _ := httpTestService(state3, secrets, HTTPClientOptions{})
		decl3 := httpTestDecl(pageSrv.URL, "http-pages")
		decl3.Source.Pagination.PageSize = 1
		decl3.Source.Incremental = nil
		decl3.Limits = &client.ConnectorLimits{MaxPages: 1, MaxObjects: 10, MaxBytes: 1 << 20}
		if _, err := svc3.Create(decl3); err != nil {
			t.Fatal(err)
		}
		run3, err := svc3.Run(context.Background(), "http-pages", client.ConnectorRunRequest{})
		if err != nil || run3.State != "failed" || run3.Error == nil || run3.Error.Code != "bounds_exceeded" || run3.Error.Retryable {
			t.Fatalf("maxPages run = %+v err=%v", run3, err)
		}
		if p := svc3.Store().loadHTTPScanProgress("http-pages"); p != nil {
			t.Fatalf("scan progress left after bounds failure: %+v", p)
		}
	})

	t.Run("duplicate record ids and manifest path collisions fail without commit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(recordJSON("dup", "dup"))
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), secrets, HTTPClientOptions{})
		if _, err := svc.Create(newDecl(srv.URL, "http-dup")); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-dup", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_inconsistent" || !run.Error.Retryable {
			t.Fatalf("duplicate run = %+v err=%v", run, err)
		}
		if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after duplicate = %v", err)
		}

		// A record id that maps onto the manifest path is refused.
		srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(recordJSON("dup"))
		}))
		defer srv2.Close()
		svc3, repo3 := httpTestService(t.TempDir(), secrets, HTTPClientOptions{})
		decl := newDecl(srv2.URL, "http-collide")
		decl.Target.PathPrefix = ""
		decl.Target.ManifestPath = "dup.json"
		if _, err := svc3.Create(decl); err != nil {
			t.Fatal(err)
		}
		run3, err := svc3.Run(context.Background(), "http-collide", client.ConnectorRunRequest{})
		if err != nil || run3.State != "failed" || run3.Error == nil || run3.Error.Code != DiagInvalidConnector {
			t.Fatalf("manifest collision run = %+v err=%v", run3, err)
		}
		if _, err := repo3.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after manifest collision = %v", err)
		}
	})

	t.Run("target_head_changed and idempotent run replay", func(t *testing.T) {
		var mu sync.Mutex
		etag := `"c1"`
		records := recordJSON("one")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			curETag, body := etag, records
			mu.Unlock()
			if r.Header.Get("If-None-Match") == curETag {
				w.Header().Set("ETag", curETag)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", curETag)
			_, _ = w.Write(body)
		}))
		defer srv.Close()
		state := t.TempDir()
		svc, repo := httpTestService(state, secrets, HTTPClientOptions{})
		if _, err := svc.Create(newDecl(srv.URL, "http-conflict")); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), "http-conflict", client.ConnectorRunRequest{IdempotencyKey: "key-1"})
		if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		// Same idempotency key + same request returns the existing run without
		// contacting the source again.
		runReplay, err := svc.Run(context.Background(), "http-conflict", client.ConnectorRunRequest{IdempotencyKey: "key-1"})
		if err != nil || runReplay.RunID != run1.RunID || runReplay.State != "succeeded" {
			t.Fatalf("idempotent replay = %+v err=%v", runReplay, err)
		}
		// A changed declaration changes the request hash; reusing the same
		// key with a different request conflicts.
		changed := newDecl(srv.URL, "http-conflict")
		changed.Description = "changed declaration"
		if _, err := svc.Update("http-conflict", changed, ""); err != nil {
			t.Fatalf("update declaration: %v", err)
		}
		if _, err := svc.Run(context.Background(), "http-conflict", client.ConnectorRunRequest{IdempotencyKey: "key-1"}); err == nil || !strings.Contains(err.Error(), "idempotency_conflict") {
			t.Fatalf("idempotency conflict error = %v", err)
		}
		// External writer moves the branch; next source change must fail
		// target_head_changed without moving the branch or checkpoint.
		ext, err := repo.StartCommit("http-raw", "main", "external")
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.PutFile(ext.ID, "external.txt", []byte("x")); err != nil {
			t.Fatal(err)
		}
		extFin, err := repo.FinishCommit(ext.ID, "external", false)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		etag = `"c2"`
		records = recordJSON("two")
		mu.Unlock()
		run2, err := svc.Run(context.Background(), "http-conflict", client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "target_head_changed" || run2.Error.Retryable {
			t.Fatalf("conflict run = %+v err=%v", run2, err)
		}
		if head, _ := repo.BranchHead("http-raw", "main"); head != extFin.ID {
			t.Fatalf("branch head on conflict = %q, want %q", head, extFin.ID)
		}
		cp, err := svc.Store().loadCheckpoint("http-conflict")
		if err != nil || cp == nil || cp.CommittedHead != run1.TargetCommit {
			t.Fatalf("checkpoint after conflict = %+v err=%v", cp, err)
		}
	})

	t.Run("corrupt manifest requires reset and fresh baseline", func(t *testing.T) {
		var mu sync.Mutex
		etag := `"m1"`
		records := recordJSON("a")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			curETag, body := etag, records
			mu.Unlock()
			if r.Header.Get("If-None-Match") == curETag {
				w.Header().Set("ETag", curETag)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", curETag)
			_, _ = w.Write(body)
		}))
		defer srv.Close()
		state := t.TempDir()
		svc, repo := httpTestService(state, secrets, HTTPClientOptions{})
		if _, err := svc.Create(newDecl(srv.URL, "http-reset")); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), "http-reset", client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		cp, _ := svc.Store().loadCheckpoint("http-reset")
		if cp == nil {
			t.Fatal("missing checkpoint")
		}
		if err := os.Remove(filepath.Join(svc.Store().manifestsDir("http-reset"), cp.CommittedManifestDigest+".json")); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		etag = `"m2"`
		records = recordJSON("a", "b")
		mu.Unlock()
		run2, err := svc.Run(context.Background(), "http-reset", client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "checkpoint_incompatible" || run2.Error.Retryable {
			t.Fatalf("corrupt manifest run = %+v err=%v", run2, err)
		}
		st, err := svc.Status("http-reset")
		if err != nil || st.State != "needs_reset" {
			t.Fatalf("status needs_reset = %+v err=%v", st, err)
		}
		if _, err := svc.ResetCheckpoint("http-reset", true); err != nil {
			t.Fatalf("reset: %v", err)
		}
		run3, err := svc.Run(context.Background(), "http-reset", client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" || run3.Counts.Added != 2 {
			t.Fatalf("post-reset run = %+v err=%v", run3, err)
		}
		if head, _ := repo.BranchHead("http-raw", "main"); head != run3.TargetCommit {
			t.Fatalf("post-reset head = %q want %q", head, run3.TargetCommit)
		}
	})
}

func TestHTTPContractLinkPaginationJSONPathAndMaxBytes(t *testing.T) {
	const token = "http-api-token-sentinel-8008"
	secrets := map[string]map[string]string{"http-api-token": {"token": token}}
	t.Run("link pagination and array JSON path", func(t *testing.T) {
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("page") {
			case "":
				_, _ = io.WriteString(w, `{"pages":[{"records":[{"id":"l1","meta":{"n":1}}]}],"next":"/api/link?page=2"}`)
			case "2":
				_, _ = io.WriteString(w, `{"pages":[{"records":[{"id":"l2","meta":{"n":2}}]}],"next":""}`)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), secrets, HTTPClientOptions{})
		decl := httpTestDecl(srv.URL+"/api/link", "http-link")
		decl.Source.Pagination = &client.ConnectorHTTPPagination{Mode: "link", NextPath: "next"}
		decl.Source.Mapping = &client.ConnectorHTTPMapping{
			ItemsPath: "$.pages[0].records",
			IDPath:    "id",
			Fields:    map[string]string{"n": "meta.n"},
		}
		decl.Source.Incremental = nil
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-link", client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.TargetCommit == "" || run.Counts.Added != 2 {
			t.Fatalf("link run = %+v err=%v", run, err)
		}
		reqs := log.snapshot()
		if len(reqs) != 2 || reqs[0].Query.Get("page") != "" || reqs[1].Query.Get("page") != "2" {
			t.Fatalf("link requests = %+v", reqs)
		}
		if got, err := repo.GetFile(run.TargetCommit, "http/l1.json"); err != nil || string(got) != `{"n":1}` {
			t.Fatalf("l1.json = %q err=%v", got, err)
		}
		if got, err := repo.GetFile(run.TargetCommit, "http/l2.json"); err != nil || string(got) != `{"n":2}` {
			t.Fatalf("l2.json = %q err=%v", got, err)
		}
	})

	t.Run("cross-origin pagination link rejected", func(t *testing.T) {
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `[]`)
		}))
		defer other.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, `{"items":[],"next":%q}`, other.URL+"/next")
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), secrets, HTTPClientOptions{})
		decl := httpTestDecl(srv.URL+"/api/link", "http-link-cross")
		decl.Source.Pagination = &client.ConnectorHTTPPagination{Mode: "link", NextPath: "next"}
		decl.Source.Mapping = &client.ConnectorHTTPMapping{ItemsPath: "items", IDPath: "id"}
		decl.Source.Incremental = nil
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-link-cross", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_inconsistent" || !run.Error.Retryable {
			t.Fatalf("cross-origin link run = %+v err=%v", run, err)
		}
		if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after cross-origin link = %v", err)
		}
	})

	t.Run("maxBytes cumulative response bound", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"id":"m1","updated_at":"2026-05-01T00:00:00Z"}]`)
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), secrets, HTTPClientOptions{})
		decl := httpTestDecl(srv.URL+"/api/pages", "http-maxbytes")
		decl.Source.Pagination = &client.ConnectorHTTPPagination{
			Mode:      "page",
			PageParam: "page",
			SizeParam: "limit",
			PageSize:  1,
			StartPage: 1,
		}
		decl.Source.Mapping = &client.ConnectorHTTPMapping{IDPath: "id"}
		decl.Source.Incremental = nil
		decl.Limits = &client.ConnectorLimits{MaxPages: 10, MaxObjects: 100, MaxBytes: 20}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-maxbytes", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "bounds_exceeded" || run.Error.Retryable {
			t.Fatalf("maxBytes run = %+v err=%v", run, err)
		}
		if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after maxBytes = %v", err)
		}
		if p := svc.Store().loadHTTPScanProgress("http-maxbytes"); p != nil {
			t.Fatalf("progress left after maxBytes: %+v", p)
		}
	})
}

func tokenSentinel() string    { return "http-api-token-" + "sentinel-9001" }
func apiKeySentinel() string   { return "http-api-key-" + "sentinel-9002" }
func passwordSentinel() string { return "http-password-" + "sentinel-9003" }
