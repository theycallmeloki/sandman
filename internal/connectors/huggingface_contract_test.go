package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

// Contract fixtures for the Hugging Face datasets/models connector. The
// fixtures under testdata/huggingface exercise strict schema validation,
// repository/revision/endpoint/prefix/token bindings, revision pinning,
// bounded listing/manifests/checkpoints, verified staging cache reuse,
// restart/resume, and classified failure paths without real Hub access.

func hfFixtureDecl(t *testing.T, name string) *client.Connector {
	t.Helper()
	decl, rep := ParseFile(filepath.Join("testdata", "huggingface", name))
	if !rep.Valid {
		t.Fatalf("fixture %s invalid: %+v", name, rep.Diagnostics)
	}
	if len(rep.Diagnostics) != 0 {
		t.Fatalf("fixture %s returned diagnostics: %+v", name, rep.Diagnostics)
	}
	return decl
}

func hfCommitSHA(t *testing.T, label string) string {
	t.Helper()
	sum := sha256.Sum256([]byte("fake-hf-commit:" + label))
	return hex.EncodeToString(sum[:20])
}

func hfTestDecl(endpoint, name, repoType, repoID, revision string) client.Connector {
	return client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       name,
		Source: client.ConnectorSource{
			Type:              "huggingface",
			Endpoint:          endpoint,
			RepoType:          repoType,
			RepoID:            repoID,
			Revision:          revision,
			Prefix:            "data",
			Include:           []string{"*.parquet", "*.json"},
			Exclude:           []string{"*.tmp"},
			MaxObjectBytes:    1 << 20,
			AllowInsecureHTTP: true,
			Token:             &client.ConnectorSecretRef{SecretRef: "hf-token"},
		},
		Target: client.ConnectorTarget{
			Repository: "hf-repo",
			Branch:     "main",
			PathPrefix: "source",
		},
		Schedule: &client.ConnectorSchedule{Mode: "manual"},
		Policy: &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1ms", MaxBackoff: "10ms"},
		},
		Limits: &client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 1 << 20},
	}
}

func hfTestService(state, token string) *Service {
	secrets := map[string]map[string]string{}
	if token != "" {
		secrets["hf-token"] = map[string]string{"token": token}
	}
	return NewService(state, secretLookupFromMap(secrets))
}

func TestHuggingFaceContractFixturesConfigurationSecretsAndRevisionPinning(t *testing.T) {
	type fixtureContract struct {
		file           string
		name           string
		endpoint       string
		repoType       string
		repoID         string
		revision       string
		prefix         string
		include        []string
		exclude        []string
		maxObjectBytes int64
		allowInsecure  bool
		secretNames    []string
		secretKinds    []string
		secretFields   []string
		repo           string
		branch         string
		targetPrefix   string
		manifestPath   string
		scheduleMode   string
		interval       string
		cron           string
		jitter         string
		nextRunAt      string
		runTimeout     time.Duration
		retry          HuggingFaceRetryPolicy
		pauseAfter     int
		limits         client.ConnectorLimits
	}
	cases := []fixtureContract{
		{
			file:           "dataset-revision.yaml",
			name:           "hf-dataset-v1",
			endpoint:       "https://hf-mirror.internal",
			repoType:       "dataset",
			repoID:         "acme/sentiment-corpus",
			revision:       "v1.2.0",
			prefix:         "data",
			include:        []string{"*.parquet", "*.jsonl"},
			exclude:        []string{"*.tmp"},
			maxObjectBytes: 64 << 20,
			allowInsecure:  false,
			secretNames:    []string{"hf-token"},
			secretKinds:    []string{"huggingface-token"},
			secretFields:   []string{"source.token"},
			repo:           "datasets-raw",
			branch:         "main",
			targetPrefix:   "hf",
			manifestPath:   ".sandman/connector-manifest.json",
			scheduleMode:   "interval",
			interval:       "10m",
			jitter:         "15s",
			nextRunAt:      "2026-12-21T10:40:15Z",
			runTimeout:     15 * time.Minute,
			retry:          HuggingFaceRetryPolicy{MaxAttempts: 3, InitialBackoff: time.Second, MaxBackoff: time.Minute},
			pauseAfter:     4,
			limits:         client.ConnectorLimits{MaxPages: 500, MaxObjects: 50000, MaxBytes: 8 << 30},
		},
		{
			file:           "model-pinned.yaml",
			name:           "hf-model-pinned",
			endpoint:       "",
			repoType:       "model",
			repoID:         "acme/tiny-model",
			revision:       "0123456789abcdef0123456789abcdef01234567",
			prefix:         "",
			include:        []string{"*.safetensors", "*.json"},
			exclude:        nil,
			maxObjectBytes: 256 << 20,
			allowInsecure:  false,
			repo:           "models-raw",
			branch:         "snapshot",
			targetPrefix:   "models",
			manifestPath:   ".sandman/hf-manifest.json",
			scheduleMode:   "cron",
			cron:           "0 3 * * *",
			jitter:         "",
			nextRunAt:      "2026-12-22T03:00:00Z",
			runTimeout:     20 * time.Minute,
			retry:          HuggingFaceRetryPolicy{MaxAttempts: 2, InitialBackoff: 500 * time.Millisecond, MaxBackoff: 30 * time.Second},
			pauseAfter:     0,
			limits:         client.ConnectorLimits{MaxPages: 200, MaxObjects: 20000, MaxBytes: 4 << 30},
		},
		{
			file:           "defaults.yaml",
			name:           "minimal-hf",
			endpoint:       "",
			repoType:       "dataset",
			repoID:         "minimal/dataset",
			revision:       "main",
			prefix:         "",
			include:        nil,
			exclude:        nil,
			maxObjectBytes: 256 << 20,
			allowInsecure:  false,
			repo:           "raw",
			branch:         "main",
			targetPrefix:   "",
			manifestPath:   ".sandman/connector-manifest.json",
			scheduleMode:   "manual",
			nextRunAt:      "",
			runTimeout:     30 * time.Minute,
			retry:          HuggingFaceRetryPolicy{MaxAttempts: 1, InitialBackoff: time.Second, MaxBackoff: time.Minute},
			pauseAfter:     0,
			limits:         client.ConnectorLimits{MaxPages: 10000, MaxObjects: 100000, MaxBytes: 10 << 30},
		},
	}
	now := time.Date(2026, 12, 21, 10, 30, 15, 0, time.UTC)
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			decl := hfFixtureDecl(t, tc.file)
			if decl.Name != tc.name || decl.Source.Type != "huggingface" {
				t.Fatalf("declaration identity = %s/%s", decl.Name, decl.Source.Type)
			}
			if decl.Source.RepoType != tc.repoType || decl.Source.RepoID != tc.repoID ||
				decl.Source.Revision != tc.revision || decl.Source.Endpoint != tc.endpoint {
				t.Fatalf("source identity = %+v", decl.Source)
			}
			if decl.Target.Repository != tc.repo || decl.Target.Branch != tc.branch ||
				decl.Target.PathPrefix != tc.targetPrefix || decl.Target.ManifestPath != tc.manifestPath {
				t.Fatalf("target = %+v", decl.Target)
			}
			if !reflect.DeepEqual(decl.Source.Include, tc.include) || !reflect.DeepEqual(decl.Source.Exclude, tc.exclude) {
				t.Fatalf("include/exclude = %v/%v", decl.Source.Include, decl.Source.Exclude)
			}
			refs := RequiredSecretRefs(*decl)
			if len(refs) != len(tc.secretNames) {
				t.Fatalf("RequiredSecretRefs = %+v", refs)
			}
			for i, ref := range refs {
				if ref.SecretName != tc.secretNames[i] || ref.Kind != tc.secretKinds[i] || ref.Field != tc.secretFields[i] {
					t.Fatalf("secret ref %d = %+v", i, ref)
				}
			}
			if got := SecretNames(*decl); !reflect.DeepEqual(got, tc.secretNames) {
				t.Fatalf("SecretNames = %v, want %v", got, tc.secretNames)
			}
			cfg, err := HuggingFaceConfigFromConnector(*decl)
			if err != nil {
				t.Fatalf("HuggingFaceConfigFromConnector: %v", err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("config Validate: %v", err)
			}
			wantCfg := HuggingFaceConfig{
				Endpoint:          tc.endpoint,
				RepoType:          tc.repoType,
				RepoID:            tc.repoID,
				Revision:          tc.revision,
				Prefix:            tc.prefix,
				Include:           tc.include,
				Exclude:           tc.exclude,
				MaxObjectBytes:    tc.maxObjectBytes,
				AllowInsecureHTTP: tc.allowInsecure,
				Retry:             tc.retry,
			}
			if !reflect.DeepEqual(cfg, wantCfg) {
				t.Fatalf("config =\n%+v\nwant\n%+v", cfg, wantCfg)
			}
			if decl.Schedule == nil || decl.Schedule.Mode != tc.scheduleMode ||
				decl.Schedule.Interval != tc.interval || decl.Schedule.Cron != tc.cron ||
				decl.Schedule.Jitter != tc.jitter || decl.Schedule.Timezone != "UTC" {
				t.Fatalf("schedule = %+v", decl.Schedule)
			}
			if next := nextRunAtFor(*decl, now); next != tc.nextRunAt {
				t.Fatalf("nextRunAt = %q, want %q", next, tc.nextRunAt)
			}
			if decl.Policy == nil {
				t.Fatal("policy defaults missing")
			}
			timeout, err := time.ParseDuration(decl.Policy.Timeout)
			if err != nil || timeout != tc.runTimeout || decl.Policy.PauseAfterConsecutiveFailures != tc.pauseAfter {
				t.Fatalf("policy = %+v (timeout %v)", decl.Policy, timeout)
			}
			if decl.Limits == nil || !reflect.DeepEqual(*decl.Limits, tc.limits) {
				t.Fatalf("limits = %+v, want %+v", decl.Limits, tc.limits)
			}

			// Spec hash covers the declaration; sourceIdentityHash covers
			// source+target. Changing revision, repoId, or a referenced token
			// secret name changes identity and therefore requires reset.
			specHash, identityHash, err := Hashes(*decl)
			if err != nil || len(specHash) != 64 || len(identityHash) != 64 {
				t.Fatalf("hashes = %q %q %v", specHash, identityHash, err)
			}
			declDesc := *decl
			declDesc.Description = "changed description"
			spec2, identity2, err := Hashes(declDesc)
			if err != nil || spec2 == specHash || identity2 != identityHash {
				t.Fatalf("description hash change: spec %s/%s identity %s/%s err=%v", specHash, spec2, identityHash, identity2, err)
			}
			declRev := *decl
			if declRev.Source.Revision == "main" {
				declRev.Source.Revision = "v2"
			} else {
				declRev.Source.Revision = "main"
			}
			_, revIdentity, err := Hashes(declRev)
			if err != nil || revIdentity == identityHash {
				t.Fatalf("revision change identity = %q err=%v (was %q)", revIdentity, err, identityHash)
			}
			declRepo := *decl
			declRepo.Source.RepoID = "acme/other-repo"
			_, repoIdentity, err := Hashes(declRepo)
			if err != nil || repoIdentity == identityHash {
				t.Fatalf("repoId change identity = %q err=%v", repoIdentity, err)
			}
			declToken := *decl
			declToken.Source.Token = &client.ConnectorSecretRef{SecretRef: "hf-token-rotated"}
			_, tokenIdentity, err := Hashes(declToken)
			if err != nil || tokenIdentity == identityHash {
				t.Fatalf("token reference change identity = %q err=%v", tokenIdentity, err)
			}

			if len(tc.secretNames) == 0 {
				return
			}
			const sentinel = "hf_dummy_SENTINEL_token_0001"
			lookup := secretLookupFromMap(map[string]map[string]string{
				"hf-token": {"token": sentinel},
			})
			statuses := CheckSecretStatuses(*decl, lookup)
			if len(statuses) != 1 || !statuses[0].Resolved || statuses[0].Outcome != "resolved" || statuses[0].Field != "source.token" {
				t.Fatalf("secret statuses = %+v", statuses)
			}
			creds, resolved, rerr := ResolveSecrets(*decl, lookup)
			if rerr != nil || len(resolved) != 1 || creds.HuggingFaceToken != sentinel {
				t.Fatalf("ResolveSecrets creds token mismatch statuses=%+v err=%+v", resolved, rerr)
			}
			rawStatuses, _ := json.Marshal(statuses)
			if strings.Contains(string(rawStatuses), sentinel) {
				t.Fatalf("secret status leaked token value: %s", rawStatuses)
			}
			redacted := creds.Redact("download https://user:pass@hf.example/x token=" + sentinel + " " + sentinel)
			if strings.Contains(redacted, sentinel) || strings.Contains(redacted, "user:pass") || strings.Contains(redacted, "token="+sentinel) {
				t.Fatalf("redaction leaked credential material: %q", redacted)
			}
			// Missing and empty referenced secrets fail closed before any
			// source request.
			_, _, rerr = ResolveSecrets(*decl, secretLookupFromMap(map[string]map[string]string{}))
			if rerr == nil || rerr.Code != "secret_missing" {
				t.Fatalf("missing secret result = %+v", rerr)
			}
			if strings.Contains(rerr.Message, sentinel) {
				t.Fatalf("missing secret error leaked value: %q", rerr.Message)
			}
			_, _, rerr = ResolveSecrets(*decl, secretLookupFromMap(map[string]map[string]string{"hf-token": {}}))
			if rerr == nil || rerr.Code != "credentials_unavailable" {
				t.Fatalf("empty secret result = %+v", rerr)
			}
		})
	}
}

func TestHuggingFaceContractFixtureFailureDiagnostics(t *testing.T) {
	cases := []struct {
		file   string
		code   string
		path   string
		noEcho string
	}{
		{file: "inline-token.yaml", code: DiagSecretValue, path: "source.token", noEcho: "dummy-token-sentinel"},
		{file: "missing-repo.yaml", code: DiagInvalidConnector, path: "source.repoId"},
		{file: "missing-repo-type.yaml", code: DiagInvalidConnector, path: "source.repoType"},
		{file: "invalid-repo-type.yaml", code: DiagInvalidValue, path: "source.repoType"},
		{file: "invalid-repo-id.yaml", code: DiagInvalidValue, path: "source.repoId"},
		{file: "unsafe-revision.yaml", code: DiagInvalidValue, path: "source.revision"},
		{file: "endpoint-userinfo.yaml", code: DiagSecretValue, path: "source.endpoint", noEcho: "dummy-userinfo-secret"},
		{file: "remote-http.yaml", code: DiagInvalidValue, path: "source.endpoint"},
		{file: "metadata-endpoint.yaml", code: DiagInvalidValue, path: "source.endpoint"},
		{file: "unsafe-prefix.yaml", code: DiagInvalidValue, path: "source.prefix"},
		{file: "unknown-field.yaml", code: DiagUnknownField, path: "source.extraction"},
		{file: "invalid-limits.yaml", code: DiagInvalidValue, path: "limits.maxObjects"},
		{file: "manifest-collides.yaml", code: DiagInvalidValue, path: "target.manifestPath"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			_, rep := ParseFile(filepath.Join("testdata", "huggingface", "invalid", tc.file))
			if rep.Valid {
				t.Fatal("invalid fixture accepted")
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("missing diagnostic %s at %s: %+v", tc.code, tc.path, rep.Diagnostics)
			}
			if tc.noEcho != "" {
				for _, d := range rep.Diagnostics {
					if strings.Contains(d.Message, tc.noEcho) {
						t.Fatalf("diagnostic echoed rejected value %q: %+v", tc.noEcho, d)
					}
				}
			}
		})
	}
}

func hfErrorCode(err error) string {
	var he *HuggingFaceError
	if errors.As(err, &he) {
		return he.Code
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func TestHuggingFaceContractRevisionPinningListingResumeCheckpointsAndLimits(t *testing.T) {
	const token = "hf_contract_token_0001"
	sha1 := hfCommitSHA(t, "pin-1")
	files := map[string][]byte{
		"data/a.parquet":   []byte("alpha-parquet"),
		"data/c.parquet":   []byte("gamma-parquet"),
		"data/scratch.tmp": []byte("scratch"),
		"data/sub/b.json":  []byte("beta-json"),
		"other/skip.json":  []byte("other"),
	}
	fake := newFakeHF("dataset", "acme/corpus")
	fake.setRequiredToken(token)
	fake.setRevision("v1.0.0", sha1, files, "data/a.parquet", "data/c.parquet", "data/sub/b.json")
	fake.setPageSize(2)
	srv := newFakeHFServer(fake)
	defer srv.Close()

	decl := hfTestDecl(srv.URL, "hf-pin", "dataset", "acme/corpus", "v1.0.0")
	cfg, err := HuggingFaceConfigFromConnector(decl)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	rec := &sleepRecorder{}
	hfclient, err := NewHuggingFaceClientFromConnector(decl, Credentials{HuggingFaceToken: token}, HuggingFaceClientOptions{Sleep: rec.sleep})
	if err != nil {
		t.Fatalf("NewHuggingFaceClientFromConnector: %v", err)
	}

	// Revision pinning: the requested mutable tag resolves to an immutable
	// commit SHA, and tree/file requests are pinned to that SHA rather than
	// the tag.
	rev, err := hfclient.ResolveRevision(context.Background())
	if err != nil || rev.SHA != sha1 || rev.ID != "acme/corpus" {
		t.Fatalf("ResolveRevision = %+v err=%v", rev, err)
	}
	seen := 0
	next := ""
	var listed []string
	for pageNum := 0; pageNum < 10; pageNum++ {
		page, err := hfclient.ListTree(context.Background(), rev.SHA, next)
		if err != nil {
			t.Fatalf("ListTree page %d: %v", pageNum, err)
		}
		seen++
		for _, e := range page.Entries {
			listed = append(listed, e.Path)
		}
		if page.NextURI == "" {
			break
		}
		if !strings.Contains(page.NextURI, "/tree/"+sha1) {
			t.Fatalf("next URI is not pinned to commit sha: %q", page.NextURI)
		}
		next = page.NextURI
	}
	if seen != 3 || len(listed) != 5 {
		t.Fatalf("tree pages=%d entries=%d listed=%v", seen, len(listed), listed)
	}
	for _, req := range fake.requestLog() {
		if strings.Contains(req.Path, "/tree/") && !strings.Contains(req.Path, "/tree/"+sha1) {
			t.Fatalf("tree request not pinned to resolved sha: %s", req.Path)
		}
		if req.Header.Get("Authorization") != "Bearer "+token {
			t.Fatalf("request missing bearer token header: %s", req.Path)
		}
	}

	// OpenFile streams a revision-pinned resolve URL and verifies the LFS
	// content digest.
	alpha := files["data/a.parquet"]
	sumA := sha256.Sum256(alpha)
	reader, err := hfclient.OpenFile(context.Background(), HuggingFaceObjectRef{
		RepoPath:  "data/a.parquet",
		Revision:  rev.SHA,
		Size:      int64(len(alpha)),
		LFSSHA256: hex.EncodeToString(sumA[:]),
	})
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	body, err := io.ReadAll(reader)
	meta := reader.Downloaded()
	_ = reader.Close()
	if err != nil || string(body) != string(alpha) || meta.SHA256 != hex.EncodeToString(sumA[:]) || meta.Size != int64(len(alpha)) {
		t.Fatalf("streamed file body=%q meta=%+v err=%v", body, meta, err)
	}
	foundResolve := false
	for _, req := range fake.requestLog() {
		if strings.HasPrefix(req.Path, "/datasets/acme/corpus/resolve/"+sha1+"/data/a.parquet") {
			foundResolve = true
		}
		if strings.Contains(req.Path, "/resolve/v1.0.0/") {
			t.Fatalf("file request used mutable tag instead of pinned sha: %s", req.Path)
		}
	}
	if !foundResolve {
		t.Fatalf("no resolve request pinned to %s in %+v", sha1, fake.requestLog())
	}

	// Scanner selection applies prefix/include/exclude and completes with a
	// cleared scratch document.
	store := NewStore(t.TempDir())
	scanner := &HuggingFaceScanner{
		Client:             hfclient,
		Store:              store,
		Connector:          decl.Name,
		SourceIdentityHash: "identity-1",
		Limits:             *decl.Limits,
	}
	scan, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	var relPaths []string
	for _, it := range scan.Items {
		relPaths = append(relPaths, it.Path)
	}
	wantPaths := []string{"a.parquet", "c.parquet", "sub/b.json"}
	if !reflect.DeepEqual(relPaths, wantPaths) {
		t.Fatalf("selected paths = %v, want %v", relPaths, wantPaths)
	}
	if scan.ResolvedRevision != sha1 || scan.Pages != 3 || scan.ListedEntries != 5 || scan.TotalBytes != int64(len("alpha-parquet")+len("gamma-parquet")+len("beta-json")) {
		t.Fatalf("scan result = %+v", scan)
	}
	if _, err := os.Stat(store.hfScanProgressPath(decl.Name)); !os.IsNotExist(err) {
		t.Fatalf("scan progress left behind after complete scan: %v", err)
	}

	// Resumable pagination: a failed page keeps rebuildable scratch and the
	// retry resumes from the next-page cursor without restarting page 1.
	countTreeCursor := func(cursor string) int {
		n := 0
		for _, req := range fake.requestLog() {
			if strings.Contains(req.Path, "/tree/") && req.Query.Get("cursor") == cursor {
				n++
			}
		}
		return n
	}
	basePageOne := countTreeCursor("")
	storeResume := NewStore(t.TempDir())
	resumeClient := hfclient
	fake.setPageSize(1)
	failed := false
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
		if !failed && strings.Contains(req.Path, "/tree/") && req.Query.Get("cursor") == "1" {
			failed = true
			writeHFTestError(w, http.StatusServiceUnavailable, "injected tree failure")
			return true
		}
		return false
	})
	resumeScanner := &HuggingFaceScanner{
		Client:             resumeClient,
		Store:              storeResume,
		Connector:          "hf-resume",
		SourceIdentityHash: "identity-resume",
		Limits:             *decl.Limits,
	}
	_, err = resumeScanner.Scan(context.Background())
	if err == nil || hfErrorCode(err) != "source_unreachable" || !hfRetryable(err) {
		t.Fatalf("failed page err = %v", err)
	}
	progress, err := storeResume.loadHFScanProgress("hf-resume")
	if err != nil || progress == nil || progress.Pages != 1 || !strings.Contains(progress.NextURI, "cursor=1") || len(progress.Items) != 1 {
		t.Fatalf("resume scratch = %+v err=%v", progress, err)
	}
	fake.setHook(nil)
	resumedScan, err := resumeScanner.Scan(context.Background())
	if err != nil || !resumedScan.Resumed || !reflect.DeepEqual(func() []string {
		var out []string
		for _, it := range resumedScan.Items {
			out = append(out, it.Path)
		}
		return out
	}(), wantPaths) {
		t.Fatalf("resumed scan = %+v err=%v", resumedScan, err)
	}
	if _, err := os.Stat(storeResume.hfScanProgressPath("hf-resume")); !os.IsNotExist(err) {
		t.Fatalf("resume scratch not cleared after completion: %v", err)
	}
	treeCursor0, treeCursor1 := countTreeCursor(""), countTreeCursor("1")
	if treeCursor0 != basePageOne+1 { // failed run page 1; resume must not restart page 1
		t.Fatalf("tree page-1 requests = %d, want %d", treeCursor0, basePageOne+1)
	}
	if treeCursor1 != 2 { // failed request + resumed success
		t.Fatalf("tree cursor=1 requests = %d, want 2", treeCursor1)
	}

	// Listing bounds fail with bounds_exceeded and discard scratch.
	fake.setPageSize(2)
	limitCases := []struct {
		name   string
		limits client.ConnectorLimits
		maxObj int64
	}{
		{name: "maxObjects", limits: client.ConnectorLimits{MaxPages: 100, MaxObjects: 2, MaxBytes: 1 << 20}},
		{name: "maxBytes", limits: client.ConnectorLimits{MaxPages: 100, MaxObjects: 100, MaxBytes: 10}},
		{name: "maxPages", limits: client.ConnectorLimits{MaxPages: 1, MaxObjects: 100, MaxBytes: 1 << 20}},
	}
	for _, tc := range limitCases {
		t.Run("limit-"+tc.name, func(t *testing.T) {
			if tc.name == "maxPages" {
				fake.setPageSize(1)
			}
			limited := *scanner
			limited.Limits = tc.limits
			_, err := limited.Scan(context.Background())
			var ae *AdapterError
			if !errors.As(err, &ae) || ae.Code != "bounds_exceeded" || ae.Retryable {
				t.Fatalf("limited scan err = %v (want bounds_exceeded)", err)
			}
			if _, statErr := os.Stat(store.hfScanProgressPath(decl.Name)); !os.IsNotExist(statErr) {
				t.Fatalf("scan progress left behind after %s: %v", tc.name, statErr)
			}
		})
	}
	// Per-file size bound also fails bounds_exceeded during scan.
	smallCfg := cfg
	smallCfg.MaxObjectBytes = 3
	smallClient, err := NewHuggingFaceClient(smallCfg, Credentials{HuggingFaceToken: token}, HuggingFaceClientOptions{Sleep: rec.sleep})
	if err != nil {
		t.Fatal(err)
	}
	smallScanner := *scanner
	smallScanner.Client = smallClient
	if _, err := smallScanner.Scan(context.Background()); hfErrorCode(err) != "bounds_exceeded" || hfRetryable(err) {
		t.Fatalf("maxObjectBytes scan err = %v", err)
	}

	// Deterministic manifest and provider-tagged checkpoint codecs.
	var items []HuggingFaceManifestItem
	var total int64
	for _, it := range scan.Items {
		data := files[it.RepoPath]
		sum := sha256.Sum256(data)
		items = append(items, HuggingFaceManifestItem{
			Path:      it.Path,
			RepoPath:  it.RepoPath,
			OID:       it.OID,
			Size:      it.Size,
			LFSSHA256: it.LFSSHA256,
			SHA256:    hex.EncodeToString(sum[:]),
		})
		total += it.Size
	}
	manifest := HuggingFaceManifest{
		SchemaVersion:     HuggingFaceManifestSchemaVersion,
		Provider:          huggingFaceProviderName,
		RepoType:          cfg.RepoType,
		RepoID:            cfg.RepoID,
		Prefix:            cfg.Prefix,
		RequestedRevision: cfg.Revision,
		ResolvedRevision:  sha1,
		Items:             items,
		TotalBytes:        total,
	}
	if err := manifest.Validate(cfg); err != nil {
		t.Fatalf("manifest validate: %v", err)
	}
	canon1, err := manifest.CanonicalBytes()
	if err != nil {
		t.Fatal(err)
	}
	canon2, _ := manifest.CanonicalBytes()
	digest, manifestBytes, err := manifest.Digest()
	if err != nil || string(canon1) != string(canon2) || digest != sha256HexBytes(manifestBytes) {
		t.Fatalf("manifest digest determinism err=%v digest=%s", err, digest)
	}
	if strings.Contains(string(canon1), token) {
		t.Fatalf("manifest leaked token: %s", canon1)
	}
	cp := HuggingFaceCheckpoint{
		SchemaVersion:           HuggingFaceCheckpointSchemaVersion,
		Provider:                huggingFaceProviderName,
		RepoType:                cfg.RepoType,
		RepoID:                  cfg.RepoID,
		Revision:                cfg.Revision,
		ResolvedRevision:        sha1,
		ScanComplete:            true,
		CommittedManifestDigest: digest,
		ItemCount:               len(items),
		TotalBytes:              total,
	}
	encoded, err := EncodeHuggingFaceCheckpoint(cp)
	if err != nil {
		t.Fatalf("EncodeHuggingFaceCheckpoint: %v", err)
	}
	decoded, err := DecodeHuggingFaceCheckpoint(encoded)
	if err != nil || !reflect.DeepEqual(decoded, cp) {
		t.Fatalf("decode checkpoint = %+v err=%v", decoded, err)
	}
	if err := decoded.ValidateForConfig(cfg); err != nil {
		t.Fatalf("checkpoint config mismatch: %v", err)
	}
	for key, value := range encoded {
		if strings.Contains(value, token) {
			t.Fatalf("checkpoint key %s leaked token: %q", key, value)
		}
	}
	// Revision/repo identity changes require reset; corrupt/newer/wrong-provider
	// checkpoints fail closed.
	revChanged := cfg
	revChanged.Revision = "v2.0.0"
	if err := decoded.ValidateForConfig(revChanged); hfErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("revision change err = %v", err)
	}
	repoChanged := cfg
	repoChanged.RepoID = "acme/other"
	if err := decoded.ValidateForConfig(repoChanged); hfErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("repo change err = %v", err)
	}
	typeChanged := cfg
	typeChanged.RepoType = "model"
	if err := decoded.ValidateForConfig(typeChanged); hfErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("repoType change err = %v", err)
	}
	if _, err := DecodeHuggingFaceCheckpoint(mapWithout(encoded, "provider")); hfErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("missing provider err = %v", err)
	}
	if _, err := DecodeHuggingFaceCheckpoint(mapWith(encoded, "provider", "s3")); hfErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("wrong provider err = %v", err)
	}
	if _, err := DecodeHuggingFaceCheckpoint(mapWith(encoded, "schemaVersion", "2")); hfErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("newer schema err = %v", err)
	}
	badProvider := decoded
	badProvider.Provider = "s3"
	if _, err := EncodeHuggingFaceCheckpoint(badProvider); hfErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("wrong provider encode err = %v", err)
	}
	invalidManifest := manifest
	invalidManifest.Items = append([]HuggingFaceManifestItem(nil), manifest.Items...)
	invalidManifest.Items[0].SHA256 = ""
	if err := invalidManifest.Validate(cfg); err == nil {
		t.Fatal("manifest with missing digest accepted")
	}
}

func TestHuggingFaceClientErrorClassificationRetriesAndRedirects(t *testing.T) {
	const token = "hf_client_SENTINEL_9001"
	sha := hfCommitSHA(t, "client-1")
	cfgBase := HuggingFaceConfig{
		RepoType:       "dataset",
		RepoID:         "acme/corpus",
		Revision:       "main",
		MaxObjectBytes: 1 << 20,
		Retry:          HuggingFaceRetryPolicy{MaxAttempts: 1, InitialBackoff: time.Millisecond, MaxBackoff: time.Second},
	}

	// Direct configuration validation and token safety.
	if _, err := NewHuggingFaceClient(HuggingFaceConfig{RepoType: "dataset", RepoID: "acme/corpus", Revision: "main", Endpoint: "https://user:pw@hf.example"}, Credentials{}, HuggingFaceClientOptions{}); hfErrorCode(err) != DiagSecretValue {
		t.Fatalf("endpoint userinfo err = %v", err)
	}
	if _, err := NewHuggingFaceClient(HuggingFaceConfig{RepoType: "dataset", RepoID: "acme/corpus", Revision: "main", Endpoint: "http://hf.example"}, Credentials{}, HuggingFaceClientOptions{}); hfErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("remote http err = %v", err)
	}
	if _, err := NewHuggingFaceClient(HuggingFaceConfig{RepoType: "dataset", RepoID: "acme/corpus", Revision: "main", Endpoint: "https://169.254.169.254"}, Credentials{}, HuggingFaceClientOptions{}); hfErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("metadata endpoint err = %v", err)
	}
	if _, err := NewHuggingFaceClient(cfgBase, Credentials{HuggingFaceToken: "bad\ntoken"}, HuggingFaceClientOptions{}); hfErrorCode(err) != "credentials_unavailable" {
		t.Fatalf("control token err = %v", err)
	}
	if _, err := NewHuggingFaceClient(cfgBase, Credentials{}, HuggingFaceClientOptions{}); err != nil {
		t.Fatalf("public token-less client should be valid: %v", err)
	}

	t.Run("rate limit retries with bounded backoff", func(t *testing.T) {
		fake := newFakeHF("dataset", "acme/corpus")
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": []byte("a")})
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			if call == 1 {
				writeHFTestError(w, http.StatusTooManyRequests, "slow down")
				return true
			}
			return false
		})
		srv := newFakeHFServer(fake)
		defer srv.Close()
		cfg := cfgBase
		cfg.Endpoint = srv.URL
		cfg.AllowInsecureHTTP = true
		cfg.Retry = HuggingFaceRetryPolicy{MaxAttempts: 2, InitialBackoff: 5 * time.Millisecond, MaxBackoff: time.Second}
		rec := &sleepRecorder{}
		client, err := NewHuggingFaceClient(cfg, Credentials{}, HuggingFaceClientOptions{Sleep: rec.sleep})
		if err != nil {
			t.Fatal(err)
		}
		rev, err := client.ResolveRevision(context.Background())
		if err != nil || rev.SHA != sha {
			t.Fatalf("retry resolve = %+v err=%v", rev, err)
		}
		if delays := rec.recorded(); len(delays) != 1 || delays[0] != 5*time.Millisecond {
			t.Fatalf("retry delays = %v", delays)
		}
		if n := len(fake.requestLog()); n != 2 {
			t.Fatalf("requests = %d, want 2", n)
		}
	})

	t.Run("auth failure non-retryable and redacted", func(t *testing.T) {
		fake := newFakeHF("dataset", "acme/corpus")
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": []byte("a")})
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `{"error":"denied %s %s"}`, token, "RESPONSE-BODY-SENTINEL")
			return true
		})
		srv := newFakeHFServer(fake)
		defer srv.Close()
		cfg := cfgBase
		cfg.Endpoint = srv.URL
		cfg.AllowInsecureHTTP = true
		cfg.Retry.MaxAttempts = 3
		client, err := NewHuggingFaceClient(cfg, Credentials{HuggingFaceToken: token}, HuggingFaceClientOptions{Sleep: (&sleepRecorder{}).sleep})
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.ResolveRevision(context.Background())
		if hfErrorCode(err) != "auth_failed" || hfRetryable(err) {
			t.Fatalf("auth err = %#v", err)
		}
		for _, sentinel := range []string{token, "RESPONSE-BODY-SENTINEL"} {
			if strings.Contains(err.Error(), sentinel) {
				t.Fatalf("auth error leaked %q: %s", sentinel, err)
			}
		}
		if n := len(fake.requestLog()); n != 1 {
			t.Fatalf("non-retryable auth requests = %d, want 1", n)
		}
	})

	t.Run("malformed responses, timeout, and cancellation", func(t *testing.T) {
		fake := newFakeHF("dataset", "acme/corpus")
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": []byte("a")})
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{not-json`)
			return true
		})
		srv := newFakeHFServer(fake)
		defer srv.Close()
		cfg := cfgBase
		cfg.Endpoint = srv.URL
		cfg.AllowInsecureHTTP = true
		client, err := NewHuggingFaceClient(cfg, Credentials{}, HuggingFaceClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.ResolveRevision(context.Background()); hfErrorCode(err) != "source_inconsistent" || !hfRetryable(err) {
			t.Fatalf("malformed response err = %v", err)
		}
		timeoutClient, err := NewHuggingFaceClient(cfgBase, Credentials{}, HuggingFaceClientOptions{
			HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return nil, context.DeadlineExceeded
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := timeoutClient.ResolveRevision(context.Background()); hfErrorCode(err) != "source_timeout" || !hfRetryable(err) {
			t.Fatalf("timeout err = %v", err)
		}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := timeoutClient.ResolveRevision(canceled); hfErrorCode(err) != "cancelled" || hfRetryable(err) {
			t.Fatalf("canceled err = %v", err)
		}
	})

	t.Run("cross-origin file redirect drops token and metadata redirect refused", func(t *testing.T) {
		var targetAuth []string
		alpha := []byte("cd-streamed-content")
		sum := sha256.Sum256(alpha)
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetAuth = append(targetAuth, r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(alpha)))
			_, _ = w.Write(alpha)
		}))
		defer target.Close()
		fake := newFakeHF("dataset", "acme/corpus")
		fake.setRevision("main", sha, map[string][]byte{"data/a.json": alpha}, "data/a.json")
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			if strings.Contains(req.Path, "/resolve/") {
				w.Header().Set("Location", target.URL+"/blob")
				w.WriteHeader(http.StatusFound)
				return true
			}
			if strings.HasPrefix(req.Path, "/api/") {
				w.Header().Set("Location", target.URL+"/api-moved")
				w.WriteHeader(http.StatusFound)
				return true
			}
			return false
		})
		srv := newFakeHFServer(fake)
		defer srv.Close()
		cfg := cfgBase
		cfg.Endpoint = srv.URL
		cfg.AllowInsecureHTTP = true
		client, err := NewHuggingFaceClient(cfg, Credentials{HuggingFaceToken: token}, HuggingFaceClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		// API metadata redirects to another origin are refused.
		if _, err := client.ResolveRevision(context.Background()); hfErrorCode(err) != "source_unreachable" || hfRetryable(err) {
			t.Fatalf("metadata redirect err = %v", err)
		}
		if len(targetAuth) == 0 {
			// target may not be hit at all for metadata redirect; reset hook to
			// allow only resolve redirect.
		}
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			if strings.Contains(req.Path, "/resolve/") {
				w.Header().Set("Location", target.URL+"/blob")
				w.WriteHeader(http.StatusFound)
				return true
			}
			return false
		})
		reader, err := client.OpenFile(context.Background(), HuggingFaceObjectRef{
			RepoPath:  "data/a.json",
			Revision:  sha,
			Size:      int64(len(alpha)),
			LFSSHA256: hex.EncodeToString(sum[:]),
		})
		if err != nil {
			t.Fatalf("redirected OpenFile: %v", err)
		}
		body, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil || string(body) != string(alpha) {
			t.Fatalf("redirected body = %q err=%v", body, err)
		}
		if len(targetAuth) != 1 || targetAuth[0] != "" {
			t.Fatalf("cross-origin redirect forwarded authorization: %v", targetAuth)
		}
	})
}

func hfManifestFromCommit(t *testing.T, repo *repostore.Store, commitID string) (HuggingFaceManifest, []byte) {
	t.Helper()
	b, err := repo.GetFile(commitID, ".sandman/connector-manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m HuggingFaceManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return m, b
}

func hfManifestItemByPath(m HuggingFaceManifest, p string) (HuggingFaceManifestItem, bool) {
	for _, it := range m.Items {
		if it.Path == p {
			return it, true
		}
	}
	return HuggingFaceManifestItem{}, false
}

func TestHuggingFaceContractCacheResumeAndIncrementalRestart(t *testing.T) {
	const token = "hf_cache_token_0001"
	sha1 := hfCommitSHA(t, "cache-commit-1")
	sha2 := hfCommitSHA(t, "cache-commit-2")
	sha3 := hfCommitSHA(t, "cache-commit-3")
	aData := []byte("alpha-parquet")
	bData := []byte("beta-json")
	rData := []byte("removed-json")
	fake := newFakeHF("dataset", "acme/cache-corpus")
	fake.setRequiredToken(token)
	fake.setRevision("v1", sha1, map[string][]byte{
		"data/a.parquet":    aData,
		"data/b.json":       bData,
		"data/removed.json": rData,
		"data/scratch.tmp":  []byte("tmp"),
	}, "data/a.parquet", "data/b.json", "data/removed.json")
	srv := newFakeHFServer(fake)
	defer srv.Close()

	state := t.TempDir()
	svc := hfTestService(state, token)
	repo := repostore.New(state)
	decl := hfTestDecl(srv.URL, "hf-cache", "dataset", "acme/cache-corpus", "v1")
	decl.Limits = &client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 10 << 20}
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}

	// First run: the second file fails after the first file has been staged
	// and cached. No commit, no checkpoint advancement, cache populated.
	failedB := false
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
		if !failedB && strings.Contains(req.Path, "/resolve/") && strings.HasSuffix(req.Path, "/data/b.json") {
			failedB = true
			writeHFTestError(w, http.StatusInternalServerError, "injected file failure")
			return true
		}
		return false
	})
	run1, err := svc.Run(context.Background(), "hf-cache", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	if run1.State != "failed" || run1.Error == nil || run1.Error.Code != "source_unreachable" || !run1.Error.Retryable || run1.TargetCommit != "" {
		t.Fatalf("run1 = %+v", run1)
	}
	if _, err := repo.BranchHead("hf-repo", "main"); !errors.Is(err, repostore.ErrNotFound) {
		t.Fatalf("branch head after failed run err = %v, want not found", err)
	}
	if cp, err := svc.Store().loadCheckpoint("hf-cache"); err != nil || cp != nil {
		t.Fatalf("checkpoint after failed run = %+v err=%v", cp, err)
	}
	shaA := sha256HexBytes(aData)
	cacheAdapter := NewHuggingFaceAdapter(repo, svc.Store())
	cacheBlob := cacheAdapter.hfCacheBlobPath("hf-cache", shaA)
	if b, err := os.ReadFile(cacheBlob); err != nil || string(b) != string(aData) {
		t.Fatalf("cached first file = %q err=%v", b, err)
	}
	if fake.resolveRequestCount("data/a.parquet") != 1 {
		t.Fatalf("a.parquet initial resolve count = %d, want 1", fake.resolveRequestCount("data/a.parquet"))
	}

	// Corrupt the cached blob; the retry must detect the hash mismatch, treat
	// it as a cache miss, re-download, repair the cache, and succeed.
	if err := os.WriteFile(cacheBlob, []byte("corrupt-cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len("corrupt-cache") != len(aData) {
		t.Fatalf("test corruption length %d != %d", len("corrupt-cache"), len(aData))
	}
	fake.setHook(nil)
	run2, err := svc.Run(context.Background(), "hf-cache", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run2: %v", err)
	}
	wantBytes := int64(len(aData) + len(bData) + len(rData))
	if run2.State != "succeeded" || run2.TargetCommit == "" || run2.BranchHeadBefore != "" || run2.BranchHeadAfter != run2.TargetCommit {
		t.Fatalf("run2 = %+v", run2)
	}
	if run2.Counts.Listed != 3 || run2.Counts.Added != 3 || run2.Counts.Unchanged != 0 || run2.Counts.Files != 3 || run2.Counts.Bytes != wantBytes {
		t.Fatalf("run2 counts = %+v", run2.Counts)
	}
	if fake.resolveRequestCount("data/a.parquet") != 2 || fake.resolveRequestCount("data/b.json") != 2 || fake.resolveRequestCount("data/removed.json") != 1 {
		t.Fatalf("resolve counts a=%d b=%d removed=%d, want 2/2/1",
			fake.resolveRequestCount("data/a.parquet"), fake.resolveRequestCount("data/b.json"), fake.resolveRequestCount("data/removed.json"))
	}
	if b, err := os.ReadFile(cacheBlob); err != nil || string(b) != string(aData) {
		t.Fatalf("repaired cache blob = %q err=%v", b, err)
	}
	for rel, want := range map[string][]byte{
		"source/a.parquet":    aData,
		"source/b.json":       bData,
		"source/removed.json": rData,
	} {
		got, err := repo.GetFile(run2.TargetCommit, rel)
		if err != nil || string(got) != string(want) {
			t.Fatalf("materialized %s = %q err=%v", rel, got, err)
		}
	}
	manifest2, manifest2Bytes := hfManifestFromCommit(t, repo, run2.TargetCommit)
	if manifest2.ResolvedRevision != sha1 || manifest2.RequestedRevision != "v1" || manifest2.RepoType != "dataset" ||
		manifest2.RepoID != "acme/cache-corpus" || manifest2.Prefix != "data" || len(manifest2.Items) != 3 || manifest2.TotalBytes != wantBytes {
		t.Fatalf("manifest2 = %+v", manifest2)
	}
	for _, it := range manifest2.Items {
		want := map[string][]byte{"a.parquet": aData, "b.json": bData, "removed.json": rData}[it.Path]
		if it.SHA256 != sha256HexBytes(want) {
			t.Fatalf("manifest item %s digest = %s, want %s", it.Path, it.SHA256, sha256HexBytes(want))
		}
	}
	cp2, err := svc.Store().loadCheckpoint("hf-cache")
	if err != nil || cp2 == nil || cp2.CommittedHead != run2.TargetCommit || cp2.CommittedManifestDigest != sha256HexBytes(manifest2Bytes) {
		t.Fatalf("checkpoint2 = %+v err=%v", cp2, err)
	}
	decodedCP, err := DecodeHuggingFaceCheckpoint(cp2.SourceCheckpoint)
	if err != nil || decodedCP.ResolvedRevision != sha1 || decodedCP.Revision != "v1" || decodedCP.ItemCount != 3 || decodedCP.TotalBytes != wantBytes || decodedCP.CommittedManifestDigest != cp2.CommittedManifestDigest {
		t.Fatalf("decoded checkpoint2 = %+v err=%v", decodedCP, err)
	}
	if _, err := os.Stat(svc.Store().pendingResultPath("hf-cache", run2.RunID)); !os.IsNotExist(err) {
		t.Fatalf("pending journal left behind: %v", err)
	}

	// Unchanged revision: no new commit and no file downloads.
	run3, err := svc.Run(context.Background(), "hf-cache", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run3: %v", err)
	}
	if run3.State != "succeeded" || run3.TargetCommit != "" {
		t.Fatalf("no-op run3 = %+v", run3)
	}
	if run3.Counts.Listed != 3 || run3.Counts.Unchanged != 3 || run3.Counts.Files != 0 || run3.Counts.Bytes != 0 {
		t.Fatalf("no-op counts = %+v", run3.Counts)
	}
	if fake.resolveRequestCount("data/a.parquet") != 2 || fake.resolveRequestCount("data/b.json") != 2 || fake.resolveRequestCount("data/removed.json") != 1 {
		t.Fatalf("no-op re-downloaded files")
	}
	if head, _ := repo.BranchHead("hf-repo", "main"); head != run2.TargetCommit {
		t.Fatalf("no-op moved branch head: %q -> %q", run2.TargetCommit, head)
	}

	// Mutable branch advances to a new immutable commit: a is unchanged and
	// reused from the manifest; b changed; c is new; e is a new path with
	// content identical to a and is served from the LFS content cache without
	// a network GET; removed is deleted.
	b2 := []byte("beta-json-v2")
	c2 := []byte("gamma-json")
	fake.setRevision("v1", sha2, map[string][]byte{
		"data/a.parquet":   aData,
		"data/b.json":      b2,
		"data/c.json":      c2,
		"data/e.parquet":   aData,
		"data/scratch.tmp": []byte("tmp"),
	}, "data/a.parquet", "data/b.json", "data/c.json", "data/e.parquet")
	run4, err := svc.Run(context.Background(), "hf-cache", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run4: %v", err)
	}
	if run4.State != "succeeded" || run4.TargetCommit == "" || run4.BranchHeadBefore != run2.TargetCommit || run4.BranchHeadAfter != run4.TargetCommit {
		t.Fatalf("run4 = %+v", run4)
	}
	if run4.Counts.Listed != 4 || run4.Counts.Unchanged != 1 || run4.Counts.Modified != 1 || run4.Counts.Added != 2 || run4.Counts.Deleted != 1 || run4.Counts.Files != 3 {
		t.Fatalf("run4 counts = %+v", run4.Counts)
	}
	if fake.resolveRequestCount("data/a.parquet") != 2 {
		t.Fatalf("unchanged a.parquet was re-downloaded: %d", fake.resolveRequestCount("data/a.parquet"))
	}
	if fake.resolveRequestCount("data/e.parquet") != 0 {
		t.Fatalf("LFS cache fallback e.parquet downloaded %d times, want 0", fake.resolveRequestCount("data/e.parquet"))
	}
	if fake.resolveRequestCount("data/c.json") != 1 {
		t.Fatalf("c.json resolve count = %d, want 1", fake.resolveRequestCount("data/c.json"))
	}
	if a, err := repo.GetFile(run4.TargetCommit, "source/a.parquet"); err != nil || string(a) != string(aData) {
		t.Fatalf("a file = %q err=%v", a, err)
	}
	if b, err := repo.GetFile(run4.TargetCommit, "source/b.json"); err != nil || string(b) != string(b2) {
		t.Fatalf("b file = %q err=%v", b, err)
	}
	if c, err := repo.GetFile(run4.TargetCommit, "source/c.json"); err != nil || string(c) != string(c2) {
		t.Fatalf("c file = %q err=%v", c, err)
	}
	if e, err := repo.GetFile(run4.TargetCommit, "source/e.parquet"); err != nil || string(e) != string(aData) {
		t.Fatalf("e file = %q err=%v", e, err)
	}
	if _, err := repo.GetFile(run4.TargetCommit, "source/removed.json"); err == nil {
		t.Fatal("deleted file removed.json is still readable")
	}
	manifest4, _ := hfManifestFromCommit(t, repo, run4.TargetCommit)
	if manifest4.ResolvedRevision != sha2 || len(manifest4.Items) != 4 {
		t.Fatalf("manifest4 = %+v", manifest4)
	}
	if it, ok := hfManifestItemByPath(manifest4, "e.parquet"); !ok || it.SHA256 != sha256HexBytes(aData) {
		t.Fatalf("manifest4 e item = %+v ok=%v", it, ok)
	}
	cp4, err := svc.Store().loadCheckpoint("hf-cache")
	if err != nil || cp4 == nil || cp4.CommittedHead != run4.TargetCommit {
		t.Fatalf("checkpoint4 = %+v err=%v", cp4, err)
	}
	decodedCP4, err := DecodeHuggingFaceCheckpoint(cp4.SourceCheckpoint)
	if err != nil || decodedCP4.ResolvedRevision != sha2 || decodedCP4.Revision != "v1" || decodedCP4.ItemCount != 4 {
		t.Fatalf("decoded checkpoint4 = %+v err=%v", decodedCP4, err)
	}

	// Restart: a fresh service over the same state resumes from the durable
	// checkpoint, remains a no-op for the unchanged revision, and publishes
	// the next incremental revision without duplicates.
	svc2 := hfTestService(state, token)
	repo2 := repostore.New(state)
	st, err := svc2.Status("hf-cache")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != run4.TargetCommit {
		t.Fatalf("status after restart = %+v err=%v", st, err)
	}
	run5, err := svc2.Run(context.Background(), "hf-cache", client.ConnectorRunRequest{})
	if err != nil || run5.State != "succeeded" || run5.TargetCommit != "" || run5.Counts.Unchanged != 4 {
		t.Fatalf("post-restart no-op = %+v err=%v", run5, err)
	}
	c3 := []byte("gamma-json-v3")
	fake.setRevision("v1", sha3, map[string][]byte{
		"data/a.parquet":   aData,
		"data/b.json":      b2,
		"data/c.json":      c3,
		"data/e.parquet":   aData,
		"data/scratch.tmp": []byte("tmp"),
	}, "data/a.parquet", "data/b.json", "data/c.json", "data/e.parquet")
	run6, err := svc2.Run(context.Background(), "hf-cache", client.ConnectorRunRequest{})
	if err != nil || run6.State != "succeeded" || run6.TargetCommit == "" || run6.BranchHeadBefore != run4.TargetCommit {
		t.Fatalf("post-restart incremental = %+v err=%v", run6, err)
	}
	if run6.Counts.Listed != 4 || run6.Counts.Unchanged != 3 || run6.Counts.Modified != 1 || run6.Counts.Added != 0 || run6.Counts.Deleted != 0 || run6.Counts.Files != 1 {
		t.Fatalf("run6 counts = %+v", run6.Counts)
	}
	if got, err := repo2.GetFile(run6.TargetCommit, "source/c.json"); err != nil || string(got) != string(c3) {
		t.Fatalf("post-restart c file = %q err=%v", got, err)
	}

	// Cache size is bounded by pruning oldest verified blobs.
	adapter := NewHuggingFaceAdapter(repo2, svc2.Store())
	adapter.pruneHFCache("hf-cache", 1)
	blobsDir := filepath.Join(adapter.hfCacheDir("hf-cache"), "blobs")
	if entries, err := os.ReadDir(blobsDir); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() && !strings.HasPrefix(e.Name(), ".tmp-") {
				t.Fatalf("cache blob %s remains after pruning to 1 byte", e.Name())
			}
		}
	}
}

func TestHuggingFaceContractFailurePathsRedactionAndReset(t *testing.T) {
	const expectedToken = "hf_expected_token_0001"
	sha1 := hfCommitSHA(t, "fail-1")
	sha2 := hfCommitSHA(t, "fail-2")
	files := map[string][]byte{
		"data/a.json": []byte("alpha"),
		"data/b.json": []byte("beta"),
	}
	newFailRepo := func() (*fakeHF, *httptest.Server) {
		fake := newFakeHF("dataset", "acme/fail-corpus")
		fake.setRequiredToken(expectedToken)
		fake.setRevision("main", sha1, files, "data/a.json", "data/b.json")
		return fake, newFakeHFServer(fake)
	}
	_ = sha2

	t.Run("auth failure redacted without checkpoint or commit", func(t *testing.T) {
		fake, srv := newFailRepo()
		defer srv.Close()
		state := t.TempDir()
		const wrongValue = "hf_" + "wrong_SENTINEL_9002"
		svc := hfTestService(state, wrongValue)
		repo := repostore.New(state)
		decl := hfTestDecl(srv.URL, "hf-auth", "dataset", "acme/fail-corpus", "main")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "hf-auth", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "auth_failed" || run.Error.Retryable {
			t.Fatalf("auth run = %+v", run)
		}
		for _, sentinel := range []string{wrongValue, expectedToken} {
			if strings.Contains(run.Error.Message, sentinel) {
				t.Fatalf("auth run leaked %q: %s", sentinel, run.Error.Message)
			}
		}
		st, err := svc.Status("hf-auth")
		if err != nil {
			t.Fatal(err)
		}
		rawStatus, _ := json.Marshal(st)
		for _, sentinel := range []string{wrongValue, expectedToken} {
			if strings.Contains(string(rawStatus), sentinel) {
				t.Fatalf("status leaked %q: %s", sentinel, rawStatus)
			}
		}
		if cp, err := svc.Store().loadCheckpoint("hf-auth"); err != nil || cp != nil {
			t.Fatalf("checkpoint after auth failure = %+v err=%v", cp, err)
		}
		if _, err := repo.BranchHead("hf-repo", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after auth failure err = %v", err)
		}
		if len(fake.requestLog()) == 0 {
			t.Fatal("auth failure did not reach the server")
		}
	})

	t.Run("missing secret fails closed before any request", func(t *testing.T) {
		fake, srv := newFailRepo()
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, "")
		decl := hfTestDecl(srv.URL, "hf-secret", "dataset", "acme/fail-corpus", "main")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		st, err := svc.Status("hf-secret")
		if err != nil || st.State != "blocked" || len(st.Secrets) != 1 || st.Secrets[0].Resolved || st.Secrets[0].Outcome != "secret_missing" {
			t.Fatalf("status with missing secret = %+v err=%v", st, err)
		}
		run, err := svc.Run(context.Background(), "hf-secret", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "secret_missing" || run.Error.Retryable {
			t.Fatalf("missing secret run = %+v", run)
		}
		if n := len(fake.requestLog()); n != 0 {
			t.Fatalf("missing secret issued %d source requests, want 0", n)
		}
	})

	t.Run("unknown revision fails invalid_connector", func(t *testing.T) {
		fake, srv := newFailRepo()
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, expectedToken)
		decl := hfTestDecl(srv.URL, "hf-missing-rev", "dataset", "acme/fail-corpus", "no-such-tag")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "hf-missing-rev", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != DiagInvalidConnector || run.Error.Retryable {
			t.Fatalf("missing revision run = %+v", run)
		}
		if len(fake.requestLog()) != 1 {
			t.Fatalf("missing revision requests = %d, want 1", len(fake.requestLog()))
		}
	})

	t.Run("content mismatch is source_changed retryable and recovers", func(t *testing.T) {
		fake, srv := newFailRepo()
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, expectedToken)
		repo := repostore.New(state)
		decl := hfTestDecl(srv.URL, "hf-changed", "dataset", "acme/fail-corpus", "main")
		decl.Policy = &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 2, InitialBackoff: "1ms", MaxBackoff: "5ms"},
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeHFRequest) bool {
			if strings.Contains(req.Path, "/resolve/") && strings.HasSuffix(req.Path, "/data/a.json") {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", "5")
				_, _ = w.Write([]byte("alphx"))
				return true
			}
			return false
		})
		run, err := svc.Run(context.Background(), "hf-changed", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "source_changed" || !run.Error.Retryable {
			t.Fatalf("changed content run = %+v", run)
		}
		if fake.resolveRequestCount("data/a.json") != 2 {
			t.Fatalf("source_changed attempts = %d, want 2", fake.resolveRequestCount("data/a.json"))
		}
		if _, err := repo.BranchHead("hf-repo", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after source_changed err = %v", err)
		}
		fake.setHook(nil)
		run2, err := svc.Run(context.Background(), "hf-changed", client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
			t.Fatalf("recovery run = %+v err=%v", run2, err)
		}
	})

	t.Run("bounds_exceeded without commit", func(t *testing.T) {
		cases := []struct {
			name     string
			mutate   func(*client.Connector)
			pageSize int
		}{
			{name: "maxObjects", mutate: func(d *client.Connector) { d.Limits.MaxObjects = 1 }},
			{name: "maxBytes", mutate: func(d *client.Connector) { d.Limits.MaxBytes = 4 }},
			{name: "maxObjectBytes", mutate: func(d *client.Connector) { d.Source.MaxObjectBytes = 3 }},
			{name: "maxPages", mutate: func(d *client.Connector) { d.Limits.MaxPages = 1 }, pageSize: 1},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fake, srv := newFailRepo()
				defer srv.Close()
				if tc.pageSize > 0 {
					fake.setPageSize(tc.pageSize)
				}
				state := t.TempDir()
				svc := hfTestService(state, expectedToken)
				repo := repostore.New(state)
				decl := hfTestDecl(srv.URL, "hf-bounds", "dataset", "acme/fail-corpus", "main")
				decl.Limits = &client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 1 << 20}
				decl.Source.MaxObjectBytes = 1 << 20
				tc.mutate(&decl)
				if _, err := svc.Create(decl); err != nil {
					t.Fatal(err)
				}
				run, err := svc.Run(context.Background(), "hf-bounds", client.ConnectorRunRequest{})
				if err != nil {
					t.Fatalf("run: %v", err)
				}
				if run.State != "failed" || run.Error == nil || run.Error.Code != "bounds_exceeded" || run.Error.Retryable {
					t.Fatalf("bounds run = %+v", run)
				}
				if _, err := repo.BranchHead("hf-repo", "main"); !errors.Is(err, repostore.ErrNotFound) {
					t.Fatalf("branch head after bounds failure err = %v", err)
				}
				if cp, err := svc.Store().loadCheckpoint("hf-bounds"); err != nil || cp != nil {
					t.Fatalf("checkpoint after bounds failure = %+v err=%v", cp, err)
				}
				if _, err := os.Stat(svc.Store().hfScanProgressPath("hf-bounds")); !os.IsNotExist(err) {
					t.Fatalf("scan progress left after bounds failure: %v", err)
				}
			})
		}
	})

	t.Run("target head change refuses publication", func(t *testing.T) {
		fake, srv := newFailRepo()
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, expectedToken)
		repo := repostore.New(state)
		decl := hfTestDecl(srv.URL, "hf-conflict", "dataset", "acme/fail-corpus", "main")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), "hf-conflict", client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		ext, err := repo.StartCommit("hf-repo", "main", "external")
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
		fake.setRevision("main", sha2, map[string][]byte{"data/a.json": []byte("alpha-v2"), "data/b.json": []byte("beta")}, "data/a.json", "data/b.json")
		run2, err := svc.Run(context.Background(), "hf-conflict", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run2: %v", err)
		}
		if run2.State != "failed" || run2.Error == nil || run2.Error.Code != "target_head_changed" || run2.Error.Retryable {
			t.Fatalf("conflict run = %+v", run2)
		}
		if head, _ := repo.BranchHead("hf-repo", "main"); head != extFin.ID {
			t.Fatalf("branch head changed on conflict: %q want %q", head, extFin.ID)
		}
		if cp, err := svc.Store().loadCheckpoint("hf-conflict"); err != nil || cp == nil || cp.CommittedHead != run1.TargetCommit {
			t.Fatalf("checkpoint advanced on conflict: %+v err=%v", cp, err)
		}
	})

	t.Run("corrupt manifest needs reset and fresh baseline", func(t *testing.T) {
		fake, srv := newFailRepo()
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, expectedToken)
		repo := repostore.New(state)
		decl := hfTestDecl(srv.URL, "hf-reset", "dataset", "acme/fail-corpus", "main")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), "hf-reset", client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		cp, err := svc.Store().loadCheckpoint("hf-reset")
		if err != nil || cp == nil {
			t.Fatalf("checkpoint = %+v err=%v", cp, err)
		}
		if err := os.Remove(filepath.Join(svc.Store().manifestsDir("hf-reset"), cp.CommittedManifestDigest+".json")); err != nil {
			t.Fatal(err)
		}
		fake.setRevision("main", sha2, map[string][]byte{"data/a.json": []byte("alpha-v2"), "data/b.json": []byte("beta")}, "data/a.json", "data/b.json")
		run2, err := svc.Run(context.Background(), "hf-reset", client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "checkpoint_incompatible" || run2.Error.Retryable {
			t.Fatalf("corrupt manifest run = %+v err=%v", run2, err)
		}
		st, err := svc.Status("hf-reset")
		if err != nil || st.State != "needs_reset" {
			t.Fatalf("status after checkpoint_incompatible = %+v err=%v", st, err)
		}
		if head, _ := repo.BranchHead("hf-repo", "main"); head != run1.TargetCommit {
			t.Fatalf("corrupt manifest run moved branch head: %q want %q", head, run1.TargetCommit)
		}
		if _, err := svc.ResetCheckpoint("hf-reset", true); err != nil {
			t.Fatalf("reset: %v", err)
		}
		run3, err := svc.Run(context.Background(), "hf-reset", client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" || run3.Counts.Added != 2 {
			t.Fatalf("post-reset run = %+v err=%v", run3, err)
		}
		manifest3, _ := hfManifestFromCommit(t, repo, run3.TargetCommit)
		if manifest3.ResolvedRevision != sha2 {
			t.Fatalf("post-reset manifest revision = %q, want %q", manifest3.ResolvedRevision, sha2)
		}
	})

	t.Run("revision update requires explicit checkpoint reset", func(t *testing.T) {
		_, srv := newFailRepo()
		defer srv.Close()
		state := t.TempDir()
		svc := hfTestService(state, expectedToken)
		decl := hfTestDecl(srv.URL, "hf-update", "dataset", "acme/fail-corpus", "main")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "hf-update", client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" {
			t.Fatalf("run = %+v err=%v", run, err)
		}
		changed := decl
		changed.Source.Revision = "v2"
		if _, err := svc.Update("hf-update", changed, ""); err == nil || !strings.Contains(err.Error(), "needs_reset") {
			t.Fatalf("revision update error = %v, want needs_reset", err)
		}
		if _, err := svc.ResetCheckpoint("hf-update", true); err != nil {
			t.Fatalf("reset: %v", err)
		}
		if _, err := svc.Update("hf-update", changed, ""); err != nil {
			t.Fatalf("update after reset: %v", err)
		}
	})
}
