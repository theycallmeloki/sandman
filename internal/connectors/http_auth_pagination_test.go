package connectors

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

// Focused HTTP connector contract tests for auth/secret handling, pagination
// modes and resumable scratch, retry/backoff/Retry-After behavior, and
// incremental/conditional polling. Deterministic in-process fakes only.

func httpSimpleDecl(endpoint, name string) client.Connector {
	decl := httpTestDecl(endpoint, name)
	decl.Source.Auth = nil
	decl.Source.Pagination = nil
	decl.Source.Mapping = &client.ConnectorHTTPMapping{IDPath: "id"}
	decl.Source.Incremental = nil
	return decl
}

func httpJSONBytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func httpRecordsBody(ids ...string) []byte {
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		items = append(items, map[string]any{"id": id})
	}
	return httpJSONBytes(items)
}

func TestHTTPContractAuthSecretLifecycleAndWarnings(t *testing.T) {
	t.Run("none auth omits credentials and secret refs", func(t *testing.T) {
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(httpRecordsBody("anonymous"))
		}))
		defer srv.Close()

		cases := []struct {
			name string
			auth *client.ConnectorHTTPAuth
		}{
			{name: "omitted", auth: nil},
			{name: "explicit-none", auth: &client.ConnectorHTTPAuth{Type: "none"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				connName := "http-noauth-" + tc.name
				svc, _ := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
				decl := httpSimpleDecl(srv.URL+"/api/items", connName)
				decl.Source.Auth = tc.auth
				if refs := RequiredSecretRefs(decl); len(refs) != 0 {
					t.Fatalf("none auth required secret refs: %+v", refs)
				}
				if _, err := svc.Create(decl); err != nil {
					t.Fatalf("create %s: %v", connName, err)
				}
				st, err := svc.Status(connName)
				if err != nil || st.State != "idle" {
					t.Fatalf("status = %+v err=%v", st, err)
				}
				joinedWarnings := strings.Join(st.Warnings, " ")
				if !strings.Contains(joinedWarnings, "allowInsecureHttp") {
					t.Fatalf("status warnings = %v, want allowInsecureHttp warning", st.Warnings)
				}
				if strings.Contains(joinedWarnings, "secret ") {
					t.Fatalf("status warnings = %v, unexpected secret warning", st.Warnings)
				}
				before := log.count()
				run, err := svc.Run(context.Background(), connName, client.ConnectorRunRequest{})
				if err != nil || run.State != "succeeded" || run.Counts.Added != 1 {
					t.Fatalf("run = %+v err=%v", run, err)
				}
				reqs := log.snapshot()[before:]
				if len(reqs) != 1 {
					t.Fatalf("requests = %d, want 1", len(reqs))
				}
				req := reqs[0]
				for _, h := range []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key", "X-Auth-Token"} {
					if got := req.Header.Get(h); got != "" {
						t.Fatalf("none auth sent %s=%q", h, got)
					}
				}
				if got := req.Header.Get("X-Tenant"); got != "acme" {
					t.Fatalf("static header X-Tenant = %q", got)
				}
				if len(req.Query) != 0 {
					t.Fatalf("none mode sent query parameters: %v", req.Query)
				}
			})
		}
	})

	t.Run("secret key aliases resolve and unusable secrets fail closed", func(t *testing.T) {
		token := "http-token-" + "alias-9101"
		password := "http-pass-" + "alias-9102"
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(httpRecordsBody("resolved"))
		}))
		defer srv.Close()

		type okCase struct {
			name   string
			auth   *client.ConnectorHTTPAuth
			secret map[string]string
			check  func(http.Header) bool
		}
		okCases := []okCase{
			{
				name:   "bearer-api-key-alias",
				auth:   &client.ConnectorHTTPAuth{Type: "bearer", Token: &client.ConnectorSecretRef{SecretRef: "sec"}},
				secret: map[string]string{"api_key": token},
				check:  func(h http.Header) bool { return h.Get("Authorization") == "Bearer "+token },
			},
			{
				name:   "bearer-sole-unlisted-key",
				auth:   &client.ConnectorHTTPAuth{Type: "bearer", Token: &client.ConnectorSecretRef{SecretRef: "sec"}},
				secret: map[string]string{"customOnly": token},
				check:  func(h http.Header) bool { return h.Get("Authorization") == "Bearer "+token },
			},
			{
				name: "basic-passwd-alias",
				auth: &client.ConnectorHTTPAuth{
					Type:     "basic",
					Username: "api-user",
					Password: &client.ConnectorSecretRef{SecretRef: "sec"},
				},
				secret: map[string]string{"passwd": password},
				check: func(h http.Header) bool {
					return h.Get("Authorization") == "Basic "+base64.StdEncoding.EncodeToString([]byte("api-user:"+password))
				},
			},
			{
				name:   "header-access-token-alias",
				auth:   &client.ConnectorHTTPAuth{Type: "header", Header: "X-Api-Key", Token: &client.ConnectorSecretRef{SecretRef: "sec"}},
				secret: map[string]string{"access_token": token},
				check:  func(h http.Header) bool { return h.Get("X-Api-Key") == token },
			},
		}
		for _, tc := range okCases {
			t.Run(tc.name, func(t *testing.T) {
				connName := "http-secret-" + tc.name
				svc, _ := httpTestService(t.TempDir(), map[string]map[string]string{"sec": tc.secret}, HTTPClientOptions{})
				decl := httpSimpleDecl(srv.URL+"/api/secret", connName)
				decl.Source.Auth = tc.auth
				if _, err := svc.Create(decl); err != nil {
					t.Fatalf("create: %v", err)
				}
				before := log.count()
				run, err := svc.Run(context.Background(), connName, client.ConnectorRunRequest{})
				if err != nil || run.State != "succeeded" {
					t.Fatalf("run = %+v err=%v", run, err)
				}
				reqs := log.snapshot()[before:]
				if len(reqs) != 1 || !tc.check(reqs[0].Header) {
					t.Fatalf("observed auth request = %+v", reqs)
				}
				raw, _ := json.Marshal(run)
				for _, value := range tc.secret {
					if strings.Contains(string(raw), value) {
						t.Fatalf("run leaked secret value: %s", raw)
					}
				}
			})
		}

		ambiguousOne := "ambiguous-" + "value-one-9103"
		ambiguousTwo := "ambiguous-" + "value-two-9104"
		injected := "header-" + "injected-9105"
		type failCase struct {
			name      string
			secret    map[string]string
			missing   bool
			wantCode  string
			sentinels []string
		}
		failCases := []failCase{
			{
				name:      "empty-token",
				secret:    map[string]string{"token": ""},
				wantCode:  "credentials_unavailable",
				sentinels: nil,
			},
			{
				name:      "whitespace-token",
				secret:    map[string]string{"token": "   "},
				wantCode:  "credentials_unavailable",
				sentinels: nil,
			},
			{
				name:      "ambiguous-unlisted-keys",
				secret:    map[string]string{"alpha": ambiguousOne, "beta": ambiguousTwo},
				wantCode:  "credentials_unavailable",
				sentinels: []string{ambiguousOne, ambiguousTwo},
			},
			{
				name:      "crlf-control-characters",
				secret:    map[string]string{"token": "tok" + "en\r\nX-Injected: " + injected},
				wantCode:  "credentials_unavailable",
				sentinels: []string{"X-Injected", injected},
			},
			{
				name:      "nul-control-character",
				secret:    map[string]string{"token": "tok" + "en\x00suffix"},
				wantCode:  "credentials_unavailable",
				sentinels: []string{"en\x00suffix"},
			},
			{
				name:      "missing-secret",
				missing:   true,
				wantCode:  "secret_missing",
				sentinels: nil,
			},
		}
		for _, tc := range failCases {
			t.Run(tc.name, func(t *testing.T) {
				secrets := map[string]map[string]string{}
				if !tc.missing {
					secrets["sec"] = tc.secret
				}
				svc, repo := httpTestService(t.TempDir(), secrets, HTTPClientOptions{})
				connName := "http-bad-secret-" + tc.name
				decl := httpSimpleDecl(srv.URL+"/api/secret", connName)
				decl.Source.Auth = &client.ConnectorHTTPAuth{Type: "bearer", Token: &client.ConnectorSecretRef{SecretRef: "sec"}}
				if _, err := svc.Create(decl); err != nil {
					t.Fatalf("create: %v", err)
				}
				st, err := svc.Status(connName)
				if err != nil || st.State != "blocked" || st.BlockedReason == nil || st.BlockedReason.Code != tc.wantCode {
					t.Fatalf("status = %+v err=%v", st, err)
				}
				if len(st.Secrets) != 1 || st.Secrets[0].Resolved || st.Secrets[0].Outcome != tc.wantCode {
					t.Fatalf("secret status = %+v", st.Secrets)
				}
				joinedWarnings := strings.Join(st.Warnings, " ")
				wantWarning := fmt.Sprintf("secret %q (source.auth.token) is not resolvable: %s", "sec", tc.wantCode)
				if !strings.Contains(joinedWarnings, wantWarning) {
					t.Fatalf("status warnings = %v, want %q", st.Warnings, wantWarning)
				}
				if !strings.Contains(joinedWarnings, "allowInsecureHttp") {
					t.Fatalf("status warnings = %v, want allowInsecureHttp warning", st.Warnings)
				}
				rawStatus, _ := json.Marshal(st)
				for _, sentinel := range tc.sentinels {
					if strings.Contains(string(rawStatus), sentinel) {
						t.Fatalf("status leaked secret sentinel %q: %s", sentinel, rawStatus)
					}
				}
				before := log.count()
				run, err := svc.Run(context.Background(), connName, client.ConnectorRunRequest{})
				if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != tc.wantCode || run.Error.Retryable {
					t.Fatalf("run = %+v err=%v", run, err)
				}
				if log.count() != before {
					t.Fatalf("unusable secret made %d requests", log.count()-before)
				}
				rawRun, _ := json.Marshal(run)
				for _, sentinel := range tc.sentinels {
					if strings.Contains(string(rawRun), sentinel) {
						t.Fatalf("run leaked secret sentinel %q: %s", sentinel, rawRun)
					}
				}
				if cp, err := svc.Store().loadCheckpoint(connName); err != nil || cp != nil {
					t.Fatalf("checkpoint after secret failure = %+v err=%v", cp, err)
				}
				if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
					t.Fatalf("branch head after secret failure = %v", err)
				}
			})
		}
	})

	t.Run("secret rotation keeps identity and ref rename requires reset", func(t *testing.T) {
		tokenOne := "http-rot-" + "token-one-9201"
		tokenTwo := "http-rot-" + "token-two-9202"
		log := &httpRequestLog{}
		var mu sync.Mutex
		currentToken := tokenOne
		etag := `"rot-1"`
		records := httpRecordsBody("a")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			mu.Lock()
			token, curETag, body := currentToken, etag, records
			mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer "+token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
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
		secrets := map[string]map[string]string{"http-api-token": {"token": tokenOne}}
		svc, _ := httpTestService(state, secrets, HTTPClientOptions{})
		decl := httpSimpleDecl(srv.URL+"/api/rotate", "http-rotate")
		decl.Source.Auth = &client.ConnectorHTTPAuth{Type: "bearer", Token: &client.ConnectorSecretRef{SecretRef: "http-api-token"}}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), "http-rotate", client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" || run1.Counts.Added != 1 {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		reqs := log.snapshot()
		if got := reqs[len(reqs)-1].Header.Get("Authorization"); got != "Bearer "+tokenOne {
			t.Fatalf("run1 Authorization = %q", got)
		}

		// Rotate only the secret value under the same name: identity and
		// checkpoint stay valid and the next run uses the new value.
		secrets["http-api-token"] = map[string]string{"token": tokenTwo}
		mu.Lock()
		currentToken = tokenTwo
		etag = `"rot-2"`
		records = httpRecordsBody("a", "b")
		mu.Unlock()
		run2, err := svc.Run(context.Background(), "http-rotate", client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" || run2.Counts.Added != 1 {
			t.Fatalf("rotated run2 = %+v err=%v", run2, err)
		}
		reqs = log.snapshot()
		if got := reqs[len(reqs)-1].Header.Get("Authorization"); got != "Bearer "+tokenTwo {
			t.Fatalf("run2 Authorization = %q, want rotated token", got)
		}
		st, err := svc.Status("http-rotate")
		if err != nil || st.State != "idle" || len(st.Secrets) != 1 || !st.Secrets[0].Resolved {
			t.Fatalf("status after rotation = %+v err=%v", st, err)
		}

		// Changing the referenced secret name changes source identity, so an
		// existing checkpoint requires an explicit reset before updating.
		secrets["http-api-token-v2"] = map[string]string{"token": tokenTwo}
		renamed := httpSimpleDecl(srv.URL+"/api/rotate", "http-rotate")
		renamed.Source.Auth = &client.ConnectorHTTPAuth{Type: "bearer", Token: &client.ConnectorSecretRef{SecretRef: "http-api-token-v2"}}
		_, err = svc.Update("http-rotate", renamed, "")
		var svcErr *Error
		if !errors.As(err, &svcErr) || svcErr.Code != "needs_reset" {
			t.Fatalf("update with renamed secret ref err = %v, want needs_reset", err)
		}
		if _, err := svc.ResetCheckpoint("http-rotate", true); err != nil {
			t.Fatalf("reset checkpoint: %v", err)
		}
		if _, err := svc.Update("http-rotate", renamed, ""); err != nil {
			t.Fatalf("update after reset: %v", err)
		}
		mu.Lock()
		etag = `"rot-3"`
		mu.Unlock()
		run3, err := svc.Run(context.Background(), "http-rotate", client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" || run3.Counts.Added != 2 {
			t.Fatalf("post-reset run3 = %+v err=%v", run3, err)
		}
		reqs = log.snapshot()
		if got := reqs[len(reqs)-1].Header.Get("Authorization"); got != "Bearer "+tokenTwo {
			t.Fatalf("run3 Authorization = %q", got)
		}
	})

	t.Run("declaration rejects control characters and sensitive URL query", func(t *testing.T) {
		urlSecret := "query-" + "sentinel-9301"
		injectedHeader := "header-" + "sentinel-9302"
		const prefix = `apiVersion: sandman.connectors/v1
kind: Connector
name: bad-http
source:
  type: http
`
		const suffix = `target:
  repository: raw
  branch: main
`
		cases := []struct {
			name string
			doc  string
			code string
			path string
			leak string
		}{
			{
				name: "static-header-control-characters",
				doc:  prefix + fmt.Sprintf("  url: https://api.example.com/items\n  headers:\n    X-Test: \"value\\r\\nX-Injected: %s\"\n", injectedHeader) + suffix,
				code: DiagInvalidValue,
				path: "source.headers.X-Test",
				leak: injectedHeader,
			},
			{
				name: "url-sensitive-query-parameter",
				doc:  prefix + fmt.Sprintf("  url: \"https://api.example.com/items?api_key=%s\"\n", urlSecret) + suffix,
				code: DiagSecretValue,
				path: "source.url",
				leak: urlSecret,
			},
			{
				name: "url-whitespace",
				doc:  prefix + "  url: \"https://api.example.com/items path\"\n" + suffix,
				code: DiagInvalidValue,
				path: "source.url",
			},
			{
				name: "basic-username-control-characters",
				doc:  prefix + "  url: https://api.example.com/items\n  auth:\n    type: basic\n    username: \"api\\r\\nuser\"\n    password:\n      secretRef: pw\n" + suffix,
				code: DiagInvalidValue,
				path: "source.auth.username",
			},
			{
				name: "header-auth-reserved-cookie",
				doc:  prefix + "  url: https://api.example.com/items\n  auth:\n    type: header\n    header: Cookie\n    token:\n      secretRef: tok\n" + suffix,
				code: DiagInvalidValue,
				path: "source.auth.header",
			},
			{
				name: "none-auth-with-username",
				doc:  prefix + "  url: https://api.example.com/items\n  auth:\n    type: none\n    username: api-user\n" + suffix,
				code: DiagInvalidValue,
				path: "source.auth.type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, rep := Parse("invalid.yaml", []byte(tc.doc))
				if rep.Valid {
					t.Fatalf("declaration unexpectedly valid")
				}
				if !hasDiag(rep, tc.code, tc.path) {
					t.Fatalf("diagnostics = %+v, want %s at %s", rep.Diagnostics, tc.code, tc.path)
				}
				raw, _ := json.Marshal(rep)
				if tc.leak != "" && strings.Contains(string(raw), tc.leak) {
					t.Fatalf("diagnostics leaked %q: %s", tc.leak, raw)
				}
			})
		}
	})
}

func TestHTTPContractPaginationModesBoundsAndScratch(t *testing.T) {
	t.Run("cursor pagination repeated next token fails source_inconsistent", func(t *testing.T) {
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("page_token") {
			case "":
				_, _ = w.Write(fakeHTTPPageJSON([]fakeHTTPRecord{{ID: "r1", Updated: "2026-07-01T00:00:00Z"}}, "p2"))
			case "p2":
				_, _ = w.Write(fakeHTTPPageJSON([]fakeHTTPRecord{{ID: "r2", Updated: "2026-07-02T00:00:00Z"}}, "p2"))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), map[string]map[string]string{"http-api-token": {"token": "http-token-" + "cursor-9401"}}, HTTPClientOptions{})
		decl := httpTestDecl(srv.URL+"/api/cursor-repeat", "http-cursor-repeat")
		decl.Source.Auth = nil
		decl.Source.Incremental = nil
		decl.Source.Mapping = &client.ConnectorHTTPMapping{ItemsPath: "data.items", IDPath: "id"}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-cursor-repeat", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_inconsistent" || !run.Error.Retryable {
			t.Fatalf("repeated cursor run = %+v err=%v", run, err)
		}
		if log.count() != 2 {
			t.Fatalf("requests = %d, want 2", log.count())
		}
		if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after repeated cursor = %v", err)
		}
		if cp, err := svc.Store().loadCheckpoint("http-cursor-repeat"); err != nil || cp != nil {
			t.Fatalf("checkpoint after repeated cursor = %+v err=%v", cp, err)
		}
		progress := svc.Store().loadHTTPScanProgress("http-cursor-repeat")
		if progress == nil || progress.Position.Cursor != "p2" || len(progress.Records) != 1 {
			t.Fatalf("resumable progress after repeated cursor = %+v", progress)
		}
	})

	t.Run("page mode startPage sizeParam and short-page stop", func(t *testing.T) {
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("p") {
			case "3":
				_, _ = w.Write(httpRecordsBody("page-3-a", "page-3-b"))
			case "4":
				_, _ = w.Write(httpRecordsBody("page-4-a"))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
		decl := httpSimpleDecl(srv.URL+"/api/page", "http-page-mode")
		decl.Source.Pagination = &client.ConnectorHTTPPagination{
			Mode:      "page",
			PageParam: "p",
			SizeParam: "per_page",
			PageSize:  2,
			StartPage: 3,
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-page-mode", client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.Counts.Added != 3 || run.Counts.Rows != 3 {
			t.Fatalf("page run = %+v err=%v", run, err)
		}
		reqs := log.snapshot()
		if len(reqs) != 2 {
			t.Fatalf("page requests = %d, want 2", len(reqs))
		}
		for i, wantPage := range []string{"3", "4"} {
			q := reqs[i].Query
			if got := q.Get("p"); got != wantPage {
				t.Fatalf("request %d p = %q, want %q", i, got, wantPage)
			}
			if got := q.Get("per_page"); got != "2" {
				t.Fatalf("request %d per_page = %q, want 2", i, got)
			}
		}
		if got, err := repo.GetFile(run.TargetCommit, "http/page-4-a.json"); err != nil || string(got) != `{"id":"page-4-a"}` {
			t.Fatalf("page-4-a.json = %q err=%v", got, err)
		}
	})

	t.Run("none mode is one request without pagination parameters", func(t *testing.T) {
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(httpRecordsBody("none-1", "none-2"))
		}))
		defer srv.Close()
		svc, _ := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
		decl := httpSimpleDecl(srv.URL+"/api/none", "http-none-mode")
		decl.Source.Pagination = &client.ConnectorHTTPPagination{
			Mode:        "none",
			PageParam:   "p",
			CursorParam: "c",
			SizeParam:   "limit",
			PageSize:    1,
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-none-mode", client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.Counts.Added != 2 {
			t.Fatalf("none mode run = %+v err=%v", run, err)
		}
		reqs := log.snapshot()
		if len(reqs) != 1 {
			t.Fatalf("none mode requests = %d, want 1", len(reqs))
		}
		if len(reqs[0].Query) != 0 {
			t.Fatalf("none mode query = %v, want no parameters", reqs[0].Query)
		}
	})

	t.Run("link header pagination and repeated link rejection", func(t *testing.T) {
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("page") {
			case "":
				w.Header().Set("Link", `</api/link-header?page=2>; rel="next"`)
				_, _ = w.Write([]byte(`{"items":[{"id":"lh1"}]}`))
			case "2":
				_, _ = w.Write([]byte(`{"items":[{"id":"lh2"}]}`))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
		decl := httpSimpleDecl(srv.URL+"/api/link-header", "http-link-header")
		decl.Source.Pagination = &client.ConnectorHTTPPagination{
			Mode:      "link",
			SizeParam: "per_page",
			PageSize:  2,
		}
		decl.Source.Mapping = &client.ConnectorHTTPMapping{ItemsPath: "items", IDPath: "id"}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-link-header", client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.Counts.Added != 2 {
			t.Fatalf("link header run = %+v err=%v", run, err)
		}
		reqs := log.snapshot()
		if len(reqs) != 2 {
			t.Fatalf("link header requests = %d, want 2", len(reqs))
		}
		if reqs[0].Query.Get("page") != "" || reqs[0].Query.Get("per_page") != "2" {
			t.Fatalf("link header request 1 query = %v", reqs[0].Query)
		}
		if reqs[1].Query.Get("page") != "2" || reqs[1].Query.Get("per_page") != "2" {
			t.Fatalf("link header request 2 query = %v", reqs[1].Query)
		}
		if got, err := repo.GetFile(run.TargetCommit, "http/lh2.json"); err != nil || string(got) != `{"id":"lh2"}` {
			t.Fatalf("lh2.json = %q err=%v", got, err)
		}

		var mu sync.Mutex
		calls := 0
		loopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Link", `</api/link-loop?page=2>; rel="next"`)
			_, _ = fmt.Fprintf(w, `{"items":[{"id":"loop-%d"}]}`, n)
		}))
		defer loopSrv.Close()
		svc2, repo2 := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
		loopDecl := httpSimpleDecl(loopSrv.URL+"/api/link-loop", "http-link-loop")
		loopDecl.Source.Pagination = &client.ConnectorHTTPPagination{Mode: "link"}
		loopDecl.Source.Mapping = &client.ConnectorHTTPMapping{ItemsPath: "items", IDPath: "id"}
		if _, err := svc2.Create(loopDecl); err != nil {
			t.Fatal(err)
		}
		loopRun, err := svc2.Run(context.Background(), "http-link-loop", client.ConnectorRunRequest{})
		if err != nil || loopRun.State != "failed" || loopRun.Error == nil || loopRun.Error.Code != "source_inconsistent" || !loopRun.Error.Retryable {
			t.Fatalf("repeated link run = %+v err=%v", loopRun, err)
		}
		if _, err := repo2.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after repeated link = %v", err)
		}
		if progress := svc2.Store().loadHTTPScanProgress("http-link-loop"); progress == nil || progress.Position.NextURL == "" {
			t.Fatalf("resumable progress after repeated link = %+v", progress)
		}
	})

	t.Run("page scratch resumes and corrupt scratch is rebuilt", func(t *testing.T) {
		log := &httpRequestLog{}
		var mu sync.Mutex
		failPage2 := true
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			page := r.URL.Query().Get("page")
			mu.Lock()
			fail := failPage2
			mu.Unlock()
			if page == "2" && fail {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch page {
			case "1":
				_, _ = w.Write(httpRecordsBody("p1", "p2"))
			case "2":
				_, _ = w.Write(httpRecordsBody("p3", "p4"))
			case "3":
				_, _ = w.Write(httpRecordsBody("p5"))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{Sleep: (&sleepRecorder{}).sleep})
		decl := httpSimpleDecl(srv.URL+"/api/resume", "http-page-resume")
		decl.Source.Pagination = &client.ConnectorHTTPPagination{
			Mode:      "page",
			PageParam: "page",
			SizeParam: "per_page",
			PageSize:  2,
			StartPage: 1,
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), "http-page-resume", client.ConnectorRunRequest{})
		if err != nil || run1.State != "failed" || run1.Error == nil || run1.Error.Code != "source_unreachable" || !run1.Error.Retryable {
			t.Fatalf("first page run = %+v err=%v", run1, err)
		}
		if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after page failure = %v", err)
		}
		if cp, err := svc.Store().loadCheckpoint("http-page-resume"); err != nil || cp != nil {
			t.Fatalf("checkpoint after page failure = %+v err=%v", cp, err)
		}
		progress := svc.Store().loadHTTPScanProgress("http-page-resume")
		if progress == nil || progress.Position.Page != 2 || progress.Pages != 1 || len(progress.Records) != 2 {
			t.Fatalf("page scan progress = %+v", progress)
		}
		mu.Lock()
		failPage2 = false
		mu.Unlock()
		before := log.count()
		run2, err := svc.Run(context.Background(), "http-page-resume", client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.Counts.Added != 5 || run2.Counts.Rows != 5 {
			t.Fatalf("resumed page run = %+v err=%v", run2, err)
		}
		reqs := log.snapshot()[before:]
		if len(reqs) != 2 || reqs[0].Query.Get("page") != "2" || reqs[1].Query.Get("page") != "3" {
			t.Fatalf("resumed page requests = %+v", reqs)
		}
		if progress := svc.Store().loadHTTPScanProgress("http-page-resume"); progress != nil {
			t.Fatalf("page scratch left after success: %+v", progress)
		}
		for _, id := range []string{"p1", "p2", "p3", "p4", "p5"} {
			if _, err := repo.GetFile(run2.TargetCommit, "http/"+id+".json"); err != nil {
				t.Fatalf("missing %s.json: %v", id, err)
			}
		}

		// Corrupt scratch is discarded, the scan restarts from startPage, and
		// an unchanged snapshot produces no new commit.
		if err := os.WriteFile(svc.Store().httpScanProgressPath("http-page-resume"), []byte("{not-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		before = log.count()
		run3, err := svc.Run(context.Background(), "http-page-resume", client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.TargetCommit != "" || run3.Counts.Unchanged != 5 {
			t.Fatalf("corrupt scratch run = %+v err=%v", run3, err)
		}
		reqs = log.snapshot()[before:]
		if len(reqs) != 3 {
			t.Fatalf("rebuilt scan requests = %d, want 3", len(reqs))
		}
		for i, wantPage := range []string{"1", "2", "3"} {
			if got := reqs[i].Query.Get("page"); got != wantPage {
				t.Fatalf("rebuilt request %d page = %q, want %q", i, got, wantPage)
			}
		}
		if progress := svc.Store().loadHTTPScanProgress("http-page-resume"); progress != nil {
			t.Fatalf("scratch left after rebuilt scan: %+v", progress)
		}
	})

	t.Run("maxObjects across pages fails bounds_exceeded and clears scratch", func(t *testing.T) {
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("page") {
			case "1":
				_, _ = w.Write(httpRecordsBody("o1", "o2"))
			case "2":
				_, _ = w.Write(httpRecordsBody("o3", "o4"))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
		decl := httpSimpleDecl(srv.URL+"/api/object-bound", "http-object-bound")
		decl.Source.Pagination = &client.ConnectorHTTPPagination{
			Mode:      "page",
			PageParam: "page",
			SizeParam: "per_page",
			PageSize:  2,
			StartPage: 1,
		}
		decl.Limits = &client.ConnectorLimits{MaxPages: 10, MaxObjects: 3, MaxBytes: 1 << 20}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-object-bound", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "bounds_exceeded" || run.Error.Retryable {
			t.Fatalf("maxObjects pages run = %+v err=%v", run, err)
		}
		if log.count() != 2 {
			t.Fatalf("maxObjects page requests = %d, want 2", log.count())
		}
		if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after maxObjects pages = %v", err)
		}
		if progress := svc.Store().loadHTTPScanProgress("http-object-bound"); progress != nil {
			t.Fatalf("scratch left after maxObjects bounds: %+v", progress)
		}
	})
}

func TestHTTPContractRetriesBackoffRetryAfterAndIncremental(t *testing.T) {
	t.Run("exponential backoff is capped at maxBackoff", func(t *testing.T) {
		var mu sync.Mutex
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n <= 4 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(httpRecordsBody("ok"))
		}))
		defer srv.Close()
		sleep := &sleepRecorder{}
		svc, _ := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{Sleep: sleep.sleep})
		decl := httpSimpleDecl(srv.URL+"/api/backoff", "http-backoff")
		decl.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 5, InitialBackoff: "10ms", MaxBackoff: "30ms"}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-backoff", client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.TargetCommit == "" {
			t.Fatalf("backoff run = %+v err=%v", run, err)
		}
		want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 30 * time.Millisecond, 30 * time.Millisecond}
		if got := sleep.recorded(); !reflect.DeepEqual(got, want) {
			t.Fatalf("backoff delays = %v, want %v", got, want)
		}
		mu.Lock()
		gotCalls := calls
		mu.Unlock()
		if gotCalls != 5 {
			t.Fatalf("backoff requests = %d, want 5", gotCalls)
		}
	})

	t.Run("retry-after http date and 408 retry", func(t *testing.T) {
		fixedNow := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		var mu sync.Mutex
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			switch n {
			case 1:
				w.Header().Set("Retry-After", fixedNow.Add(3*time.Second).Format(http.TimeFormat))
				w.WriteHeader(http.StatusServiceUnavailable)
			case 2:
				w.WriteHeader(http.StatusRequestTimeout)
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(httpRecordsBody("after-retry"))
			}
		}))
		defer srv.Close()
		sleep := &sleepRecorder{}
		opts := HTTPClientOptions{
			Now:   func() time.Time { return fixedNow },
			Sleep: sleep.sleep,
		}
		svc, _ := httpTestService(t.TempDir(), map[string]map[string]string{}, opts)
		decl := httpSimpleDecl(srv.URL+"/api/retry-after", "http-retry-after")
		decl.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "10s"}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-retry-after", client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.TargetCommit == "" {
			t.Fatalf("retry-after run = %+v err=%v", run, err)
		}
		want := []time.Duration{3 * time.Second, 20 * time.Millisecond}
		if got := sleep.recorded(); !reflect.DeepEqual(got, want) {
			t.Fatalf("retry-after delays = %v, want %v", got, want)
		}
	})

	t.Run("non-retryable statuses do not consume attempts", func(t *testing.T) {
		cases := []struct {
			name     string
			status   int
			wantCode string
		}{
			{name: "forbidden", status: http.StatusForbidden, wantCode: "auth_failed"},
			{name: "unprocessable", status: http.StatusUnprocessableEntity, wantCode: DiagInvalidConnector},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				log := &httpRequestLog{}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					log.add(r)
					w.WriteHeader(tc.status)
				}))
				defer srv.Close()
				sleep := &sleepRecorder{}
				svc, repo := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{Sleep: sleep.sleep})
				decl := httpSimpleDecl(srv.URL+"/api/status", "http-status-"+tc.name)
				decl.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "100ms"}
				if _, err := svc.Create(decl); err != nil {
					t.Fatal(err)
				}
				run, err := svc.Run(context.Background(), "http-status-"+tc.name, client.ConnectorRunRequest{})
				if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != tc.wantCode || run.Error.Retryable {
					t.Fatalf("status run = %+v err=%v", run, err)
				}
				if log.count() != 1 {
					t.Fatalf("status %d requests = %d, want 1", tc.status, log.count())
				}
				if len(sleep.recorded()) != 0 {
					t.Fatalf("status %d retry sleeps = %v", tc.status, sleep.recorded())
				}
				if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
					t.Fatalf("branch head after status %d = %v", tc.status, err)
				}
			})
		}
	})

	t.Run("request timeout aborts slow response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(httpRecordsBody("late"))
			}
		}))
		defer srv.Close()
		svc, repo := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
		decl := httpSimpleDecl(srv.URL+"/api/slow", "http-slow")
		decl.Source.RequestTimeout = "20ms"
		decl.Policy.Timeout = "5s"
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "http-slow", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_timeout" || !run.Error.Retryable {
			t.Fatalf("slow response run = %+v err=%v", run, err)
		}
		if _, err := repo.BranchHead("http-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after timeout = %v", err)
		}
	})

	t.Run("POST incremental numeric cursor and query pagination", func(t *testing.T) {
		log := &httpRequestLog{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			body, _ := io.ReadAll(r.Body)
			if len(body) != 0 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			q := r.URL.Query()
			since, page := q.Get("since"), q.Get("page")
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"post-etag"`)
			switch page {
			case "1":
				switch since {
				case "9":
					_, _ = w.Write(httpJSONBytes([]map[string]any{
						{"id": "r1", "version": "9"},
						{"id": "r2", "version": "10"},
					}))
				case "10":
					_, _ = w.Write(httpJSONBytes([]map[string]any{
						{"id": "r4", "version": "11"},
					}))
				default:
					w.WriteHeader(http.StatusBadRequest)
				}
			case "2":
				if since != "9" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write(httpJSONBytes([]map[string]any{
					{"id": "r3", "version": "2"},
				}))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		svc, _ := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
		decl := httpSimpleDecl(srv.URL+"/api/events", "http-post-incremental")
		decl.Source.Method = "POST"
		decl.Source.Pagination = &client.ConnectorHTTPPagination{
			Mode:      "page",
			PageParam: "page",
			SizeParam: "per_page",
			PageSize:  2,
			StartPage: 1,
		}
		decl.Source.Incremental = &client.ConnectorHTTPIncremental{
			CursorPath:    "version",
			CursorParam:   "since",
			InitialCursor: "9",
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), "http-post-incremental", client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" || run1.Counts.Added != 3 || run1.Counts.Rows != 3 {
			t.Fatalf("POST run1 = %+v err=%v", run1, err)
		}
		reqs := log.snapshot()
		if len(reqs) != 2 {
			t.Fatalf("POST run1 requests = %d, want 2", len(reqs))
		}
		for i, wantPage := range []string{"1", "2"} {
			if reqs[i].Method != http.MethodPost {
				t.Fatalf("request %d method = %q", i, reqs[i].Method)
			}
			q := reqs[i].Query
			if q.Get("page") != wantPage || q.Get("per_page") != "2" || q.Get("since") != "9" {
				t.Fatalf("request %d query = %v", i, q)
			}
		}
		cp, err := svc.Store().loadCheckpoint("http-post-incremental")
		if err != nil || cp == nil || cp.SourceCheckpoint["cursor"] != "10" {
			t.Fatalf("POST checkpoint cursor = %+v err=%v", cp, err)
		}

		before := log.count()
		run2, err := svc.Run(context.Background(), "http-post-incremental", client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.Counts.Added != 1 || run2.Counts.Rows != 4 {
			t.Fatalf("POST run2 = %+v err=%v", run2, err)
		}
		reqs = log.snapshot()[before:]
		if len(reqs) != 1 {
			t.Fatalf("POST run2 requests = %d, want 1", len(reqs))
		}
		if reqs[0].Query.Get("since") != "10" || reqs[0].Query.Get("page") != "1" || reqs[0].Query.Get("per_page") != "2" {
			t.Fatalf("POST run2 query = %v", reqs[0].Query)
		}
		if reqs[0].Header.Get("If-None-Match") != "" || reqs[0].Header.Get("If-Modified-Since") != "" {
			t.Fatalf("POST sent conditional headers: %+v", reqs[0].Header)
		}
		cp, err = svc.Store().loadCheckpoint("http-post-incremental")
		if err != nil || cp == nil || cp.SourceCheckpoint["cursor"] != "11" {
			t.Fatalf("POST run2 checkpoint cursor = %+v err=%v", cp, err)
		}
	})

	t.Run("incremental RFC3339 cursor compares instants", func(t *testing.T) {
		log := &httpRequestLog{}
		const initial = "2025-12-31T00:00:00Z"
		const laterInstant = "2025-12-31T23:00:00Z"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			since := r.URL.Query().Get("since")
			w.Header().Set("Content-Type", "application/json")
			switch since {
			case initial:
				_, _ = w.Write(httpJSONBytes([]map[string]any{
					{"id": "t1", "updated_at": "2026-01-01T00:00:00+02:00"},
					{"id": "t2", "updated_at": laterInstant},
				}))
			case laterInstant:
				_, _ = w.Write(httpJSONBytes([]map[string]any{
					{"id": "t3", "updated_at": "2026-01-01T01:00:00Z"},
				}))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		svc, _ := httpTestService(t.TempDir(), map[string]map[string]string{}, HTTPClientOptions{})
		decl := httpSimpleDecl(srv.URL+"/api/timestamps", "http-incremental-timestamps")
		decl.Source.Incremental = &client.ConnectorHTTPIncremental{
			CursorPath:    "updated_at",
			CursorParam:   "since",
			InitialCursor: initial,
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), "http-incremental-timestamps", client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" || run1.Counts.Added != 2 {
			t.Fatalf("timestamp run1 = %+v err=%v", run1, err)
		}
		reqs := log.snapshot()
		if len(reqs) != 1 || reqs[0].Query.Get("since") != initial {
			t.Fatalf("timestamp first query = %+v", reqs)
		}
		cp, err := svc.Store().loadCheckpoint("http-incremental-timestamps")
		if err != nil || cp == nil || cp.SourceCheckpoint["cursor"] != laterInstant {
			t.Fatalf("timestamp checkpoint = %+v err=%v", cp, err)
		}
		before := log.count()
		run2, err := svc.Run(context.Background(), "http-incremental-timestamps", client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.Counts.Added != 1 || run2.Counts.Rows != 3 {
			t.Fatalf("timestamp run2 = %+v err=%v", run2, err)
		}
		reqs = log.snapshot()[before:]
		if len(reqs) != 1 || reqs[0].Query.Get("since") != laterInstant {
			t.Fatalf("timestamp second query = %+v", reqs)
		}
		cp, err = svc.Store().loadCheckpoint("http-incremental-timestamps")
		if err != nil || cp == nil || cp.SourceCheckpoint["cursor"] != "2026-01-01T01:00:00Z" {
			t.Fatalf("timestamp run2 checkpoint = %+v err=%v", cp, err)
		}
	})
}
