package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

func hfAuthTestToken(label string) string {
	// Built at runtime so the literal never resembles a provider token.
	return strings.Join([]string{"hf", "sentinel", label}, "_")
}

func hfStageTestBlob(t *testing.T, repo *repostore.Store, data []byte) *repostore.StagedBlob {
	t.Helper()
	blob, err := repo.StageBlob(bytes.NewReader(data), int64(len(data))+16)
	if err != nil {
		t.Fatalf("StageBlob: %v", err)
	}
	return blob
}

func TestHuggingFaceContractAuthSecretResolutionAndRedaction(t *testing.T) {
	decl := hfTestDecl("https://hf-mirror.internal", "hf-auth-secret", "dataset", "acme/corpus", "main")
	lookupWith := func(data map[string]string) SecretLookup {
		return secretLookupFromMap(map[string]map[string]string{"hf-token": data})
	}

	keys := []string{"token", "hf_token", "hfToken", "accessToken", "access_token", "value", "secret", "unlisted_key"}
	for _, key := range keys {
		t.Run("secret-key-"+key, func(t *testing.T) {
			value := hfAuthTestToken("key-" + key)
			lookup := lookupWith(map[string]string{key: value})
			creds, statuses, rerr := ResolveSecrets(decl, lookup)
			if rerr != nil || len(statuses) != 1 || creds.HuggingFaceToken != value {
				t.Fatalf("ResolveSecrets key=%s creds.Token=%q statuses=%+v err=%+v", key, creds.HuggingFaceToken, statuses, rerr)
			}
			if !statuses[0].Resolved || statuses[0].Outcome != "resolved" || statuses[0].Name != "hf-token" || statuses[0].Field != "source.token" {
				t.Fatalf("secret status = %+v", statuses[0])
			}
			statuses = CheckSecretStatuses(decl, lookup)
			if len(statuses) != 1 || !statuses[0].Resolved || statuses[0].Outcome != "resolved" {
				t.Fatalf("CheckSecretStatuses = %+v", statuses)
			}
			raw, _ := json.Marshal(statuses)
			if strings.Contains(string(raw), value) {
				t.Fatalf("secret status leaked token value: %s", raw)
			}
			redacted := creds.Redact("Authorization: Bearer " + value + " token=" + value + " https://user:pass@hf.example/x")
			for _, leaked := range []string{value, "user:pass"} {
				if strings.Contains(redacted, leaked) {
					t.Fatalf("redaction leaked %q: %q", leaked, redacted)
				}
			}
		})
	}

	t.Run("preferred key wins over fallback", func(t *testing.T) {
		preferred := hfAuthTestToken("preferred")
		fallback := hfAuthTestToken("fallback")
		creds, _, rerr := ResolveSecrets(decl, lookupWith(map[string]string{"secret": fallback, "hf_token": preferred}))
		if rerr != nil || creds.HuggingFaceToken != preferred {
			t.Fatalf("preferred key selection = %q err=%+v", creds.HuggingFaceToken, rerr)
		}
	})

	t.Run("ambiguous keys fail closed", func(t *testing.T) {
		one := hfAuthTestToken("ambiguous-one")
		two := hfAuthTestToken("ambiguous-two")
		lookup := lookupWith(map[string]string{"first": one, "second": two})
		_, _, rerr := ResolveSecrets(decl, lookup)
		if rerr == nil || rerr.Code != "credentials_unavailable" || rerr.Retryable {
			t.Fatalf("ambiguous secret err = %+v", rerr)
		}
		for _, value := range []string{one, two} {
			if strings.Contains(rerr.Message, value) {
				t.Fatalf("ambiguous secret error leaked %q: %s", value, rerr.Message)
			}
		}
		statuses := CheckSecretStatuses(decl, lookup)
		if len(statuses) != 1 || statuses[0].Resolved || statuses[0].Outcome != "credentials_unavailable" {
			t.Fatalf("ambiguous secret status = %+v", statuses)
		}
	})

	t.Run("whitespace empty and missing secrets", func(t *testing.T) {
		_, _, rerr := ResolveSecrets(decl, lookupWith(map[string]string{"token": " \t\n "}))
		if rerr == nil || rerr.Code != "credentials_unavailable" {
			t.Fatalf("whitespace secret err = %+v", rerr)
		}
		statuses := CheckSecretStatuses(decl, lookupWith(map[string]string{"token": " "}))
		if len(statuses) != 1 || statuses[0].Resolved || statuses[0].Outcome != "credentials_unavailable" {
			t.Fatalf("whitespace secret status = %+v", statuses)
		}
		_, _, rerr = ResolveSecrets(decl, secretLookupFromMap(map[string]map[string]string{}))
		if rerr == nil || rerr.Code != "secret_missing" {
			t.Fatalf("missing secret err = %+v", rerr)
		}
		statuses = CheckSecretStatuses(decl, secretLookupFromMap(map[string]map[string]string{}))
		if len(statuses) != 1 || statuses[0].Resolved || statuses[0].Outcome != "secret_missing" {
			t.Fatalf("missing secret status = %+v", statuses)
		}
	})

	t.Run("control characters fail closed as credentials_unavailable", func(t *testing.T) {
		for _, bad := range []string{
			"bad" + "\n" + "value",
			"bad" + "\r" + "value",
			"bad" + "\x00" + "value",
		} {
			lookup := lookupWith(map[string]string{"token": bad})
			_, _, rerr := ResolveSecrets(decl, lookup)
			if rerr == nil || rerr.Code != "credentials_unavailable" || rerr.Retryable {
				t.Fatalf("control-char secret err = %+v (token %q)", rerr, bad)
			}
			if strings.Contains(rerr.Message, bad) {
				t.Fatalf("control-char error leaked token: %q", rerr.Message)
			}
			statuses := CheckSecretStatuses(decl, lookup)
			if len(statuses) != 1 || statuses[0].Resolved || statuses[0].Outcome != "credentials_unavailable" {
				t.Fatalf("control-char secret status = %+v", statuses)
			}
		}
	})
}

func TestHuggingFaceContractAuthTokenHeadersRotationAndServiceRedaction(t *testing.T) {
	sha := hfCommitSHA(t, "auth-header")
	fileData := []byte("auth-token-content")
	newAuthRepo := func(token, name string) (*fakeHF, *httptest.Server) {
		fake := newFakeHF("dataset", "acme/auth-corpus")
		fake.setRequiredToken(token)
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": fileData}, "data/a.json")
		srv := newFakeHFServer(fake)
		t.Cleanup(srv.Close)
		return fake, srv
	}

	t.Run("token only in bearer header and absent from durable state", func(t *testing.T) {
		token := hfAuthTestToken("headers")
		fake, srv := newAuthRepo(token, "hf-auth-header")
		state := t.TempDir()
		svc := hfTestService(state, token)
		name := "hf-auth-header"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/auth-corpus", "main")
		if _, err := svc.Create(decl); err != nil {
			t.Fatalf("create: %v", err)
		}
		run, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.TargetCommit == "" {
			t.Fatalf("run = %+v err=%v", run, err)
		}
		requests := fake.requestLog()
		if len(requests) == 0 {
			t.Fatal("no source requests were recorded")
		}
		sawResolve := false
		for _, req := range requests {
			if req.Header.Get("Authorization") != "Bearer "+token {
				t.Fatalf("request %s authorization header = %q, want bearer token", req.Path, req.Header.Get("Authorization"))
			}
			if strings.Contains(req.Path, token) || strings.Contains(req.RawPath, token) || strings.Contains(req.RawQuery, token) {
				t.Fatalf("token leaked into request URL: path=%q rawPath=%q query=%q", req.Path, req.RawPath, req.RawQuery)
			}
			if strings.Contains(req.Path, "/resolve/") {
				sawResolve = true
			}
		}
		if !sawResolve {
			t.Fatal("run did not issue a file resolve request")
		}
		st, err := svc.Status(name)
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		rawStatus, _ := json.Marshal(st)
		if strings.Contains(string(rawStatus), token) {
			t.Fatalf("status leaked token value: %s", rawStatus)
		}
		// Durable connector/state files must never contain the token value.
		err = filepath.WalkDir(state, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			b, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			if bytes.Contains(b, []byte(token)) {
				t.Fatalf("durable state file %s leaked token value", path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk state: %v", err)
		}
	})

	t.Run("auth failure redacted and token rotation without reset", func(t *testing.T) {
		goodToken := hfAuthTestToken("good")
		badToken := hfAuthTestToken("bad")
		rotatedToken := hfAuthTestToken("rotated")
		bodySentinel := "AUTH-BODY-SENTINEL"
		fake, srv := newAuthRepo(goodToken, "hf-auth-rotate")
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"error":"denied %s %s %s"}`, badToken, goodToken, bodySentinel)
			return true
		})
		state := t.TempDir()
		secrets := map[string]map[string]string{"hf-token": {"token": badToken}}
		svc := NewService(state, secretLookupFromMap(secrets))
		name := "hf-auth-rotate"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/auth-corpus", "main")
		decl.Policy = &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 3, InitialBackoff: "1ms", MaxBackoff: "2ms"},
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatalf("create: %v", err)
		}
		run, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "auth_failed" || run.Error.Retryable {
			t.Fatalf("auth failure run = %+v", run)
		}
		if got := len(fake.requestLog()); got != 1 {
			t.Fatalf("auth failure requests = %d, want 1 (non-retryable)", got)
		}
		rawRun, _ := json.Marshal(run)
		st, err := svc.Status(name)
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		rawStatus, _ := json.Marshal(st)
		record, err := svc.RunRecord(name, run.RunID)
		if err != nil {
			t.Fatalf("run record: %v", err)
		}
		rawRecord, _ := json.Marshal(record)
		for _, surface := range []string{string(rawRun), string(rawStatus), string(rawRecord)} {
			for _, leaked := range []string{badToken, goodToken, bodySentinel} {
				if strings.Contains(surface, leaked) {
					t.Fatalf("auth failure surface leaked %q: %s", leaked, surface)
				}
			}
		}
		if cp, err := svc.Store().loadCheckpoint(name); err != nil || cp != nil {
			t.Fatalf("checkpoint after auth failure = %+v err=%v", cp, err)
		}
		if _, err := repostore.New(state).BranchHead("hf-repo", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after auth failure err = %v, want not found", err)
		}

		// Rotating the value under the same secret name takes effect on the
		// next attempt without changing source identity or resetting state.
		fake.setHook(nil)
		secrets["hf-token"]["token"] = goodToken
		run2, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
			t.Fatalf("run after token rotation = %+v err=%v", run2, err)
		}
		beforeRotation := len(fake.requestLog())
		fake.setRequiredToken(rotatedToken)
		secrets["hf-token"]["token"] = rotatedToken
		run3, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.TargetCommit != "" {
			t.Fatalf("rotated-token no-op run = %+v err=%v", run3, err)
		}
		rotatedRequests := fake.requestLog()[beforeRotation:]
		if len(rotatedRequests) == 0 {
			t.Fatal("rotated-token run made no requests")
		}
		for _, req := range rotatedRequests {
			if req.Header.Get("Authorization") != "Bearer "+rotatedToken {
				t.Fatalf("rotated run request %s used authorization %q", req.Path, req.Header.Get("Authorization"))
			}
		}
		st2, err := svc.Status(name)
		if err != nil || st2.Checkpoint.CommittedHead != run2.TargetCommit {
			t.Fatalf("status after rotation = %+v err=%v", st2, err)
		}
	})

	t.Run("missing token against private repo fails auth without retry", func(t *testing.T) {
		required := hfAuthTestToken("private")
		fake, srv := newAuthRepo(required, "hf-auth-public")
		state := t.TempDir()
		svc := hfTestService(state, "")
		name := "hf-auth-public"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/auth-corpus", "main")
		decl.Source.Token = nil
		decl.Policy = &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 3, InitialBackoff: "1ms", MaxBackoff: "2ms"},
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatalf("create: %v", err)
		}
		run, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "auth_failed" || run.Error.Retryable {
			t.Fatalf("public-private auth run = %+v", run)
		}
		requests := fake.requestLog()
		if len(requests) != 1 {
			t.Fatalf("private repo unauthenticated requests = %d, want 1", len(requests))
		}
		if auth := requests[0].Header.Get("Authorization"); auth != "" {
			t.Fatalf("token-less request sent Authorization %q", auth)
		}
		if strings.Contains(run.Error.Message, required) {
			t.Fatalf("auth error leaked required token: %s", run.Error.Message)
		}
	})

	t.Run("unresolvable secret blocks before any request", func(t *testing.T) {
		token := hfAuthTestToken("ambiguous")
		fake, srv := newAuthRepo(token, "hf-auth-ambiguous")
		state := t.TempDir()
		one := hfAuthTestToken("one")
		two := hfAuthTestToken("two")
		svc := NewService(state, secretLookupFromMap(map[string]map[string]string{
			"hf-token": {"first": one, "second": two},
		}))
		name := "hf-auth-ambiguous"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/auth-corpus", "main")
		if _, err := svc.Create(decl); err != nil {
			t.Fatalf("create: %v", err)
		}
		st, err := svc.Status(name)
		if err != nil || st.State != "blocked" || len(st.Secrets) != 1 ||
			st.Secrets[0].Resolved || st.Secrets[0].Outcome != "credentials_unavailable" {
			t.Fatalf("ambiguous secret status = %+v err=%v", st, err)
		}
		run, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "credentials_unavailable" || run.Error.Retryable {
			t.Fatalf("ambiguous secret run = %+v", run)
		}
		if n := len(fake.requestLog()); n != 0 {
			t.Fatalf("ambiguous secret issued %d source requests, want 0", n)
		}
		rawStatus, _ := json.Marshal(st)
		for _, value := range []string{one, two} {
			if strings.Contains(string(rawStatus), value) {
				t.Fatalf("status leaked secret value %q: %s", value, rawStatus)
			}
		}
	})
}

func TestHuggingFaceContractCacheVerificationReuseAndReset(t *testing.T) {
	t.Run("cache verification LFS fallback corruption and key cleanup", func(t *testing.T) {
		state := t.TempDir()
		repo := repostore.New(state)
		adapter := NewHuggingFaceAdapter(repo, NewStore(state))
		name := "hf-cache-unit"
		rev := hfCommitSHA(t, "cache-unit")
		data := []byte("cached-file-content")
		sha := sha256HexBytes(data)
		item := HuggingFaceScanItem{
			Path:      "data/a.json",
			RepoPath:  "data/a.json",
			Size:      int64(len(data)),
			LFSSHA256: sha,
		}
		storeVerified := func() {
			blob := hfStageTestBlob(t, repo, data)
			adapter.storeCache(name, rev, item, blob)
			repo.Discard(blob)
		}
		storeVerified()
		blobPath := adapter.hfCacheBlobPath(name, sha)
		keyPath := adapter.hfCacheKeyPath(name, rev, item.RepoPath)
		if b, err := os.ReadFile(blobPath); err != nil || !bytes.Equal(b, data) {
			t.Fatalf("cached blob = %q err=%v", b, err)
		}
		if b, err := os.ReadFile(keyPath); err != nil || strings.TrimSpace(string(b)) != sha {
			t.Fatalf("cache key = %q err=%v", b, err)
		}
		hit := adapter.stageFromCache(name, rev, item, 1<<20)
		if hit == nil || !hit.fromCache || hit.sha256 != sha || hit.size != int64(len(data)) || hit.blob == nil {
			t.Fatalf("verified cache hit = %+v", hit)
		}
		repo.Discard(hit.blob)

		// Same-size corruption must be detected by re-hashing and discarded.
		if err := os.WriteFile(blobPath, bytes.Repeat([]byte("x"), len(data)), 0o600); err != nil {
			t.Fatal(err)
		}
		if hit := adapter.stageFromCache(name, rev, item, 1<<20); hit != nil {
			repo.Discard(hit.blob)
			t.Fatalf("corrupt cache entry was accepted: %+v", hit)
		}
		for _, p := range []string{blobPath, keyPath} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("corrupt cache entry %s was not removed: %v", p, err)
			}
		}

		// A stale key whose digest disagrees with the advertised LFS id is
		// dropped, but the content-addressed LFS blob is still usable.
		storeVerified()
		otherSha := sha256HexBytes([]byte("some-other-content"))
		if err := os.WriteFile(keyPath, []byte(otherSha+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		hit = adapter.stageFromCache(name, rev, item, 1<<20)
		if hit == nil || hit.sha256 != sha || !hit.fromCache {
			t.Fatalf("LFS fallback cache hit = %+v", hit)
		}
		repo.Discard(hit.blob)
		if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
			t.Fatalf("stale key was not removed: %v", err)
		}

		// Malformed key entries are removed and treated as misses.
		noLFS := item
		noLFS.LFSSHA256 = ""
		if err := os.WriteFile(keyPath, []byte("not-a-sha256\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if hit := adapter.stageFromCache(name, rev, noLFS, 1<<20); hit != nil {
			repo.Discard(hit.blob)
			t.Fatalf("malformed key produced hit: %+v", hit)
		}
		if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
			t.Fatalf("malformed key was not removed: %v", err)
		}

		// Keyed non-LFS entries still verify by staged digest and size.
		if err := os.WriteFile(keyPath, []byte(sha+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if hit := adapter.stageFromCache(name, rev, noLFS, 1<<20); hit == nil || hit.sha256 != sha {
			t.Fatalf("keyed cache hit = %+v", hit)
		} else {
			repo.Discard(hit.blob)
		}

		// A size mismatch is removed even when the key digest matches.
		if err := os.WriteFile(blobPath, data[:len(data)/2], 0o600); err != nil {
			t.Fatal(err)
		}
		if hit := adapter.stageFromCache(name, rev, noLFS, 1<<20); hit != nil {
			repo.Discard(hit.blob)
			t.Fatalf("size-mismatched cache entry accepted: %+v", hit)
		}
		for _, p := range []string{blobPath, keyPath} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("size-mismatched entry %s was not removed: %v", p, err)
			}
		}
	})

	t.Run("cache pruning evicts oldest blobs and matching keys", func(t *testing.T) {
		state := t.TempDir()
		repo := repostore.New(state)
		adapter := NewHuggingFaceAdapter(repo, NewStore(state))
		name := "hf-cache-prune"
		rev := hfCommitSHA(t, "cache-prune")
		oldData := []byte("old-blob")
		newData := []byte("newer-blob")
		oldItem := HuggingFaceScanItem{Path: "data/old.json", RepoPath: "data/old.json", Size: int64(len(oldData))}
		newItem := HuggingFaceScanItem{Path: "data/new.json", RepoPath: "data/new.json", Size: int64(len(newData))}
		oldBlob := hfStageTestBlob(t, repo, oldData)
		adapter.storeCache(name, rev, oldItem, oldBlob)
		repo.Discard(oldBlob)
		newBlob := hfStageTestBlob(t, repo, newData)
		adapter.storeCache(name, rev, newItem, newBlob)
		repo.Discard(newBlob)

		oldBase := time.Now().Add(-2 * time.Hour)
		newBase := time.Now().Add(-1 * time.Hour)
		oldBlobPath := adapter.hfCacheBlobPath(name, sha256HexBytes(oldData))
		newBlobPath := adapter.hfCacheBlobPath(name, sha256HexBytes(newData))
		oldKeyPath := adapter.hfCacheKeyPath(name, rev, oldItem.RepoPath)
		newKeyPath := adapter.hfCacheKeyPath(name, rev, newItem.RepoPath)
		if err := os.Chtimes(oldBlobPath, oldBase, oldBase); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(newBlobPath, newBase, newBase); err != nil {
			t.Fatal(err)
		}
		adapter.pruneHFCache(name, int64(len(newData)))
		if _, err := os.Stat(oldBlobPath); !os.IsNotExist(err) {
			t.Fatalf("oldest blob survived pruning: %v", err)
		}
		if _, err := os.Stat(oldKeyPath); !os.IsNotExist(err) {
			t.Fatalf("oldest key survived pruning: %v", err)
		}
		if b, err := os.ReadFile(newBlobPath); err != nil || !bytes.Equal(b, newData) {
			t.Fatalf("newest blob = %q err=%v", b, err)
		}
		if b, err := os.ReadFile(newKeyPath); err != nil || strings.TrimSpace(string(b)) != sha256HexBytes(newData) {
			t.Fatalf("newest key = %q err=%v", b, err)
		}
	})

	t.Run("LFS digest mismatch is retried never cached and never committed", func(t *testing.T) {
		token := hfAuthTestToken("lfs")
		sha := hfCommitSHA(t, "lfs-mismatch")
		alpha := []byte("alpha-lfs-content")
		altered := bytes.Repeat([]byte("z"), len(alpha))
		fake := newFakeHF("dataset", "acme/lfs-corpus")
		fake.setRequiredToken(token)
		fake.setRevision("main", sha, map[string][]byte{"data/a.parquet": alpha}, "data/a.parquet")
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			if strings.Contains(req.Path, "/resolve/") && strings.HasSuffix(req.Path, "/data/a.parquet") {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(alpha)))
				_, _ = w.Write(altered)
				return true
			}
			return false
		})
		srv := newFakeHFServer(fake)
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, token)
		name := "hf-lfs-mismatch"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/lfs-corpus", "main")
		decl.Policy = &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 2, InitialBackoff: "1ms", MaxBackoff: "2ms"},
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatalf("create: %v", err)
		}
		run, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "source_changed" || !run.Error.Retryable {
			t.Fatalf("LFS mismatch run = %+v", run)
		}
		if got := fake.resolveRequestCount("data/a.parquet"); got != 2 {
			t.Fatalf("LFS mismatch resolve attempts = %d, want 2", got)
		}
		repo := repostore.New(state)
		if cp, err := svc.Store().loadCheckpoint(name); err != nil || cp != nil {
			t.Fatalf("checkpoint after LFS mismatch = %+v err=%v", cp, err)
		}
		if _, err := repo.BranchHead("hf-repo", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after LFS mismatch err = %v", err)
		}
		cacheAdapter := NewHuggingFaceAdapter(repo, svc.Store())
		for _, bad := range [][]byte{alpha, altered} {
			if _, err := os.Stat(cacheAdapter.hfCacheBlobPath(name, sha256HexBytes(bad))); !os.IsNotExist(err) {
				t.Fatalf("unverified content was cached: %v", err)
			}
		}

		fake.setHook(nil)
		run2, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
			t.Fatalf("recovery run = %+v err=%v", run2, err)
		}
		if b, err := os.ReadFile(cacheAdapter.hfCacheBlobPath(name, sha256HexBytes(alpha))); err != nil || !bytes.Equal(b, alpha) {
			t.Fatalf("verified cache blob = %q err=%v", b, err)
		}
		manifest, _ := hfManifestFromCommit(t, repo, run2.TargetCommit)
		it, ok := hfManifestItemByPath(manifest, "a.parquet")
		if !ok || it.LFSSHA256 != sha256HexBytes(alpha) || it.SHA256 != sha256HexBytes(alpha) {
			t.Fatalf("manifest LFS item = %+v ok=%v", it, ok)
		}
	})

	t.Run("reset clears staging cache while retaining commits", func(t *testing.T) {
		token := hfAuthTestToken("reset")
		sha := hfCommitSHA(t, "cache-reset")
		data := []byte("reset-cache-content")
		fake := newFakeHF("dataset", "acme/reset-corpus")
		fake.setRequiredToken(token)
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": data}, "data/a.json")
		srv := newFakeHFServer(fake)
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, token)
		repo := repostore.New(state)
		name := "hf-cache-reset"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/reset-corpus", "main")
		if _, err := svc.Create(decl); err != nil {
			t.Fatalf("create: %v", err)
		}
		run1, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		cacheAdapter := NewHuggingFaceAdapter(repo, svc.Store())
		blobPath := cacheAdapter.hfCacheBlobPath(name, sha256HexBytes(data))
		if _, err := os.Stat(blobPath); err != nil {
			t.Fatalf("expected cache blob after run1: %v", err)
		}
		if _, err := svc.ResetCheckpoint(name, true); err != nil {
			t.Fatalf("reset: %v", err)
		}
		if _, err := os.Stat(cacheAdapter.hfCacheDir(name)); !os.IsNotExist(err) {
			t.Fatalf("staging cache survived reset: %v", err)
		}
		if cp, err := svc.Store().loadCheckpoint(name); err != nil || cp != nil {
			t.Fatalf("checkpoint after reset = %+v err=%v", cp, err)
		}
		if head, err := repo.BranchHead("hf-repo", "main"); err != nil || head != run1.TargetCommit {
			t.Fatalf("branch head after reset = %q err=%v, want %q", head, err, run1.TargetCommit)
		}
		if b, err := repo.GetFile(run1.TargetCommit, "source/a.json"); err != nil || !bytes.Equal(b, data) {
			t.Fatalf("retained commit file = %q err=%v", b, err)
		}
		run2, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" || run2.BranchHeadBefore != run1.TargetCommit {
			t.Fatalf("post-reset run = %+v err=%v", run2, err)
		}
		if run2.Counts.Added != 1 || run2.Counts.Unchanged != 0 {
			t.Fatalf("post-reset counts = %+v, want fresh baseline", run2.Counts)
		}
		if got := fake.resolveRequestCount("data/a.json"); got != 2 {
			t.Fatalf("post-reset resolve count = %d, want 2", got)
		}
	})
}

func TestHuggingFaceContractRateAndErrorBehavior(t *testing.T) {
	sha := hfCommitSHA(t, "rate-errors")
	makeClient := func(t *testing.T, fake *fakeHF, maxAttempts int, initial, maxBackoff time.Duration, rec *sleepRecorder) (*HuggingFaceClient, *httptest.Server) {
		t.Helper()
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": []byte("alpha")})
		srv := newFakeHFServer(fake)
		t.Cleanup(srv.Close)
		cfg := HuggingFaceConfig{
			Endpoint:          srv.URL,
			AllowInsecureHTTP: true,
			RepoType:          "dataset",
			RepoID:            "acme/corpus",
			Revision:          "main",
			MaxObjectBytes:    1 << 20,
			Retry:             HuggingFaceRetryPolicy{MaxAttempts: maxAttempts, InitialBackoff: initial, MaxBackoff: maxBackoff},
		}
		client, err := NewHuggingFaceClient(cfg, Credentials{}, HuggingFaceClientOptions{Sleep: rec.sleep})
		if err != nil {
			t.Fatalf("NewHuggingFaceClient: %v", err)
		}
		return client, srv
	}

	t.Run("status classification retry and backoff bounds", func(t *testing.T) {
		cases := []struct {
			name     string
			status   int
			code     string
			retry    bool
			requests int
			sleeps   []time.Duration
		}{
			{name: "unauthorized", status: http.StatusUnauthorized, code: "auth_failed", retry: false, requests: 1},
			{name: "forbidden", status: http.StatusForbidden, code: "auth_failed", retry: false, requests: 1},
			{name: "rate limited", status: http.StatusTooManyRequests, code: "rate_limited", retry: true, requests: 3, sleeps: []time.Duration{2 * time.Millisecond, 3 * time.Millisecond}},
			{name: "request timeout", status: http.StatusRequestTimeout, code: "source_timeout", retry: true, requests: 3, sleeps: []time.Duration{2 * time.Millisecond, 3 * time.Millisecond}},
			{name: "server error", status: http.StatusInternalServerError, code: "source_unreachable", retry: true, requests: 3, sleeps: []time.Duration{2 * time.Millisecond, 3 * time.Millisecond}},
			{name: "conflict", status: http.StatusConflict, code: "source_inconsistent", retry: true, requests: 3, sleeps: []time.Duration{2 * time.Millisecond, 3 * time.Millisecond}},
			{name: "bad request", status: http.StatusBadRequest, code: DiagInvalidConnector, retry: false, requests: 1},
			{name: "missing metadata", status: http.StatusNotFound, code: DiagInvalidConnector, retry: false, requests: 1},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fake := newFakeHF("dataset", "acme/corpus")
				fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
					if tc.status == http.StatusTooManyRequests {
						w.Header().Set("Retry-After", "3600")
					}
					writeHFTestError(w, tc.status, "server-error-body-sentinel")
					return true
				})
				rec := &sleepRecorder{}
				client, _ := makeClient(t, fake, 3, 2*time.Millisecond, 3*time.Millisecond, rec)
				_, err := client.ResolveRevision(context.Background())
				if hfErrorCode(err) != tc.code || hfRetryable(err) != tc.retry {
					t.Fatalf("error = %#v, want code=%s retryable=%v", err, tc.code, tc.retry)
				}
				if strings.Contains(err.Error(), "server-error-body-sentinel") {
					t.Fatalf("error leaked response body: %v", err)
				}
				if got := len(fake.requestLog()); got != tc.requests {
					t.Fatalf("requests = %d, want %d", got, tc.requests)
				}
				if got := rec.recorded(); len(got) != len(tc.sleeps) {
					t.Fatalf("sleeps = %v, want %v", got, tc.sleeps)
				} else {
					for i := range tc.sleeps {
						if got[i] != tc.sleeps[i] {
							t.Fatalf("sleeps = %v, want %v", got, tc.sleeps)
						}
					}
				}
			})
		}
	})

	t.Run("file not found is retryable source_changed", func(t *testing.T) {
		fake := newFakeHF("dataset", "acme/corpus")
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			writeHFTestError(w, http.StatusNotFound, "file gone")
			return true
		})
		rec := &sleepRecorder{}
		client, _ := makeClient(t, fake, 3, 2*time.Millisecond, 3*time.Millisecond, rec)
		_, err := client.OpenFile(context.Background(), HuggingFaceObjectRef{
			RepoPath: "data/a.json",
			Revision: sha,
			Size:     5,
		})
		if hfErrorCode(err) != "source_changed" || !hfRetryable(err) {
			t.Fatalf("missing file err = %#v", err)
		}
		if got := len(fake.requestLog()); got != 3 {
			t.Fatalf("missing file requests = %d, want 3", got)
		}
		if got := rec.recorded(); len(got) != 2 {
			t.Fatalf("missing file sleeps = %v, want 2", got)
		}
	})

	t.Run("transient failure recovers and exhaustion stays bounded", func(t *testing.T) {
		fake := newFakeHF("dataset", "acme/corpus")
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			if call == 1 {
				writeHFTestError(w, http.StatusTooManyRequests, "slow down")
				return true
			}
			return false
		})
		rec := &sleepRecorder{}
		client, _ := makeClient(t, fake, 4, 10*time.Millisecond, 15*time.Millisecond, rec)
		rev, err := client.ResolveRevision(context.Background())
		if err != nil || rev.SHA != sha {
			t.Fatalf("retried resolve = %+v err=%v", rev, err)
		}
		if got := rec.recorded(); len(got) != 1 || got[0] != 10*time.Millisecond {
			t.Fatalf("retry sleeps = %v", got)
		}

		fake2 := newFakeHF("dataset", "acme/corpus")
		fake2.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			writeHFTestError(w, http.StatusServiceUnavailable, "unavailable")
			return true
		})
		rec2 := &sleepRecorder{}
		client2, _ := makeClient(t, fake2, 5, 10*time.Millisecond, 15*time.Millisecond, rec2)
		_, err = client2.ResolveRevision(context.Background())
		if hfErrorCode(err) != "source_unreachable" || !hfRetryable(err) {
			t.Fatalf("exhausted retry err = %#v", err)
		}
		if got := len(fake2.requestLog()); got != 5 {
			t.Fatalf("exhausted retry requests = %d, want 5", got)
		}
		wantSleeps := []time.Duration{10 * time.Millisecond, 15 * time.Millisecond, 15 * time.Millisecond, 15 * time.Millisecond}
		if got := rec2.recorded(); len(got) != len(wantSleeps) {
			t.Fatalf("bounded sleeps = %v, want %v", got, wantSleeps)
		} else {
			for i := range wantSleeps {
				if got[i] != wantSleeps[i] {
					t.Fatalf("bounded sleeps = %v, want %v", got, wantSleeps)
				}
			}
		}
	})

	t.Run("service rate limit exhaustion keeps state unchanged and redacts", func(t *testing.T) {
		token := hfAuthTestToken("ratelimit")
		shaRate := hfCommitSHA(t, "rate-service")
		data := []byte("rate-limited-content")
		bodySentinel := "RATE-BODY-SENTINEL"
		fake := newFakeHF("dataset", "acme/rate-corpus")
		fake.setRequiredToken(token)
		fake.setRevision("main", shaRate, map[string][]byte{"data/a.json": data}, "data/a.json")
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			w.Header().Set("Retry-After", "3600")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `{"error":"slow down %s %s"}`, token, bodySentinel)
			return true
		})
		srv := newFakeHFServer(fake)
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, token)
		name := "hf-rate-limit"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/rate-corpus", "main")
		decl.Policy = &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 2, InitialBackoff: "1ms", MaxBackoff: "2ms"},
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatalf("create: %v", err)
		}
		run, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "rate_limited" || !run.Error.Retryable {
			t.Fatalf("rate limit run = %+v", run)
		}
		if got := len(fake.requestLog()); got != 2 {
			t.Fatalf("rate limit requests = %d, want 2", got)
		}
		rawRun, _ := json.Marshal(run)
		st, err := svc.Status(name)
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		rawStatus, _ := json.Marshal(st)
		for _, surface := range []string{string(rawRun), string(rawStatus), run.Error.Message} {
			for _, leaked := range []string{token, bodySentinel} {
				if strings.Contains(surface, leaked) {
					t.Fatalf("rate limit surface leaked %q: %s", leaked, surface)
				}
			}
		}
		repo := repostore.New(state)
		if cp, err := svc.Store().loadCheckpoint(name); err != nil || cp != nil {
			t.Fatalf("checkpoint after rate limit = %+v err=%v", cp, err)
		}
		if _, err := repo.BranchHead("hf-repo", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after rate limit err = %v", err)
		}

		fake.setHook(nil)
		run2, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" || run2.Counts.Added != 1 {
			t.Fatalf("recovery run after rate limit = %+v err=%v", run2, err)
		}
		if b, err := repo.GetFile(run2.TargetCommit, "source/a.json"); err != nil || !bytes.Equal(b, data) {
			t.Fatalf("materialized file after rate limit = %q err=%v", b, err)
		}
	})
}

func TestHuggingFaceContractCheckpointRecoveryAndPendingJournal(t *testing.T) {
	t.Run("finished commit journal is adopted once across restart", func(t *testing.T) {
		authToken := hfAuthTestToken("recover")
		sha := hfCommitSHA(t, "recover-journal")
		data := []byte("recovered-content")
		fake := newFakeHF("dataset", "acme/recover-corpus")
		fake.setRequiredToken(authToken)
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": data}, "data/a.json")
		srv := newFakeHFServer(fake)
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, authToken)
		name := "hf-recover"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/recover-corpus", "main")
		info, err := svc.Create(decl)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		runID := "run-hfrecover00000001"
		now := time.Now().UTC().Format(time.RFC3339Nano)
		run := client.ConnectorRun{
			SchemaVersion:      client.ConnectorSchemaVersion,
			RunID:              runID,
			Connector:          name,
			Trigger:            "manual",
			DefinitionVersion:  info.Version,
			SpecHash:           info.SpecHash,
			SourceIdentityHash: info.SourceIdentityHash,
			LeaseOwner:         "daemon",
			State:              "staging",
			Attempts:           1,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := svc.Store().saveRun(&run); err != nil {
			t.Fatal(err)
		}
		if err := svc.Store().writeLease(name, runID, "daemon"); err != nil {
			t.Fatal(err)
		}
		creds, _, rerr := ResolveSecrets(info.Definition, secretLookupFromMap(map[string]map[string]string{"hf-token": {"token": authToken}}))
		if rerr != nil {
			t.Fatalf("ResolveSecrets: %+v", rerr)
		}
		repo := repostore.New(state)
		adapter := NewHuggingFaceAdapter(repo, svc.Store())
		res, err := adapter.Sync(context.Background(), SyncRequest{
			Connector:          info.Definition,
			DefinitionVersion:  info.Version,
			SpecHash:           info.SpecHash,
			SourceIdentityHash: info.SourceIdentityHash,
			RunID:              runID,
			Credentials:        creds,
		})
		if err != nil {
			t.Fatalf("direct adapter Sync: %v", err)
		}
		if res.TargetCommit == "" || res.Counts.Added != 1 {
			t.Fatalf("direct sync result = %+v", res)
		}
		pendingPath := svc.Store().pendingResultPath(name, runID)
		pendingBytes, err := os.ReadFile(pendingPath)
		if err != nil {
			t.Fatalf("expected pending journal before recovery: %v", err)
		}
		if bytes.Contains(pendingBytes, []byte(authToken)) {
			t.Fatalf("pending journal leaked token: %s", pendingBytes)
		}
		if cp, _ := svc.Store().loadCheckpoint(name); cp != nil {
			t.Fatalf("checkpoint should not exist before recovery: %+v", cp)
		}

		svc2 := hfTestService(state, authToken)
		st, err := svc2.Status(name)
		if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != res.TargetCommit {
			t.Fatalf("status after recovery = %+v err=%v", st, err)
		}
		recovered, err := svc2.RunRecord(name, runID)
		if err != nil || recovered.State != "succeeded" || recovered.TargetCommit != res.TargetCommit || recovered.Counts.Added != 1 {
			t.Fatalf("recovered run = %+v err=%v", recovered, err)
		}
		if _, err := os.Stat(pendingPath); !os.IsNotExist(err) {
			t.Fatalf("pending journal not cleared: %v", err)
		}
		if _, err := os.Stat(svc2.Store().leasePath(name)); !os.IsNotExist(err) {
			t.Fatalf("lease not cleared after recovery: %v", err)
		}
		cp, err := svc2.Store().loadCheckpoint(name)
		if err != nil || cp == nil || cp.CommittedHead != res.TargetCommit {
			t.Fatalf("recovered checkpoint = %+v err=%v", cp, err)
		}
		decoded, err := DecodeHuggingFaceCheckpoint(cp.SourceCheckpoint)
		if err != nil || decoded.ResolvedRevision != sha || decoded.ItemCount != 1 {
			t.Fatalf("recovered source checkpoint = %+v err=%v", decoded, err)
		}
		if err := svc2.Recover(); err != nil {
			t.Fatalf("second recovery: %v", err)
		}
		runNoop, err := svc2.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || runNoop.State != "succeeded" || runNoop.TargetCommit != "" || runNoop.Counts.Unchanged != 1 {
			t.Fatalf("post-recovery no-op = %+v err=%v", runNoop, err)
		}
		if got := fake.resolveRequestCount("data/a.json"); got != 1 {
			t.Fatalf("post-recovery resolve count = %d, want 1", got)
		}
	})

	t.Run("stale active run settles interrupted without checkpoint", func(t *testing.T) {
		authToken := hfAuthTestToken("stale")
		sha := hfCommitSHA(t, "stale-run")
		data := []byte("stale-content")
		fake := newFakeHF("dataset", "acme/stale-corpus")
		fake.setRequiredToken(authToken)
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": data}, "data/a.json")
		srv := newFakeHFServer(fake)
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, authToken)
		name := "hf-stale"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/stale-corpus", "main")
		info, err := svc.Create(decl)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		runID := "run-hfstale000000001"
		now := time.Now().UTC().Format(time.RFC3339Nano)
		stale := client.ConnectorRun{
			SchemaVersion:      client.ConnectorSchemaVersion,
			RunID:              runID,
			Connector:          name,
			Trigger:            "manual",
			DefinitionVersion:  info.Version,
			SpecHash:           info.SpecHash,
			SourceIdentityHash: info.SourceIdentityHash,
			LeaseOwner:         "daemon",
			State:              "staging",
			Attempts:           1,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := svc.Store().saveRun(&stale); err != nil {
			t.Fatal(err)
		}
		if err := svc.Store().writeLease(name, runID, "daemon"); err != nil {
			t.Fatal(err)
		}
		svc2 := hfTestService(state, authToken)
		recovered, err := svc2.RunRecord(name, runID)
		if err != nil || recovered.State != "failed" || recovered.Error == nil ||
			recovered.Error.Code != "interrupted" || !recovered.Error.Retryable {
			t.Fatalf("stale run after restart = %+v err=%v", recovered, err)
		}
		if _, err := os.Stat(svc2.Store().leasePath(name)); !os.IsNotExist(err) {
			t.Fatalf("stale lease not cleared: %v", err)
		}
		if cp, err := svc2.Store().loadCheckpoint(name); err != nil || cp != nil {
			t.Fatalf("checkpoint after stale run = %+v err=%v", cp, err)
		}
		run1, err := svc2.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" {
			t.Fatalf("run after stale recovery = %+v err=%v", run1, err)
		}
	})

	t.Run("pending journal is discarded when branch head moved", func(t *testing.T) {
		authToken := hfAuthTestToken("moved")
		sha1 := hfCommitSHA(t, "moved-1")
		sha2 := hfCommitSHA(t, "moved-2")
		fake := newFakeHF("dataset", "acme/moved-corpus")
		fake.setRequiredToken(authToken)
		fake.setRevision("main", sha1, map[string][]byte{"data/a.json": []byte("alpha-v1")}, "data/a.json")
		srv := newFakeHFServer(fake)
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, authToken)
		name := "hf-moved"
		decl := hfTestDecl(srv.URL, name, "dataset", "acme/moved-corpus", "main")
		info, err := svc.Create(decl)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		run1, err := svc.Run(context.Background(), name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		cpBefore, err := svc.Store().loadCheckpoint(name)
		if err != nil || cpBefore == nil || cpBefore.CommittedHead != run1.TargetCommit {
			t.Fatalf("checkpoint after run1 = %+v err=%v", cpBefore, err)
		}
		fake.setRevision("main", sha2, map[string][]byte{"data/a.json": []byte("alpha-v2")}, "data/a.json")
		runID := "run-hfmoved0000000001"
		now := time.Now().UTC().Format(time.RFC3339Nano)
		run := client.ConnectorRun{
			SchemaVersion:      client.ConnectorSchemaVersion,
			RunID:              runID,
			Connector:          name,
			Trigger:            "manual",
			DefinitionVersion:  info.Version,
			SpecHash:           info.SpecHash,
			SourceIdentityHash: info.SourceIdentityHash,
			LeaseOwner:         "daemon",
			State:              "staging",
			Attempts:           1,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := svc.Store().saveRun(&run); err != nil {
			t.Fatal(err)
		}
		if err := svc.Store().writeLease(name, runID, "daemon"); err != nil {
			t.Fatal(err)
		}
		creds, _, rerr := ResolveSecrets(info.Definition, secretLookupFromMap(map[string]map[string]string{"hf-token": {"token": authToken}}))
		if rerr != nil {
			t.Fatalf("ResolveSecrets: %+v", rerr)
		}
		repo := repostore.New(state)
		adapter := NewHuggingFaceAdapter(repo, svc.Store())
		res2, err := adapter.Sync(context.Background(), SyncRequest{
			Connector:          info.Definition,
			DefinitionVersion:  info.Version,
			SpecHash:           info.SpecHash,
			SourceIdentityHash: info.SourceIdentityHash,
			RunID:              runID,
			Credentials:        creds,
		})
		if err != nil || res2.TargetCommit == "" || res2.TargetCommit == run1.TargetCommit {
			t.Fatalf("direct adapter run2 = %+v err=%v", res2, err)
		}
		ext, err := repo.StartCommit("hf-repo", "main", "external")
		if err != nil {
			t.Fatalf("external commit start: %v", err)
		}
		if err := repo.PutFile(ext.ID, "external.txt", []byte("x")); err != nil {
			t.Fatalf("external put: %v", err)
		}
		extFin, err := repo.FinishCommit(ext.ID, "external", false)
		if err != nil {
			t.Fatalf("external commit finish: %v", err)
		}

		svc2 := hfTestService(state, authToken)
		recovered, err := svc2.RunRecord(name, runID)
		if err != nil || recovered.State != "failed" || recovered.Error == nil ||
			recovered.Error.Code != "target_head_changed" || recovered.Error.Retryable {
			t.Fatalf("moved-head recovered run = %+v err=%v", recovered, err)
		}
		if _, err := os.Stat(svc2.Store().pendingResultPath(name, runID)); !os.IsNotExist(err) {
			t.Fatalf("moved-head pending journal not cleared: %v", err)
		}
		cpAfter, err := svc2.Store().loadCheckpoint(name)
		if err != nil || cpAfter == nil || cpAfter.CommittedHead != cpBefore.CommittedHead {
			t.Fatalf("checkpoint advanced on moved head: %+v err=%v", cpAfter, err)
		}
		if head, err := repo.BranchHead("hf-repo", "main"); err != nil || head != extFin.ID {
			t.Fatalf("branch head after moved-head recovery = %q err=%v, want %q", head, err, extFin.ID)
		}
	})
}
