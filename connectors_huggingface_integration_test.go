package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	"sandman/internal/connectors"
)

// rootFakeHF is a minimal in-process Hugging Face Hub server for the
// daemon-level connector integration test (revision resolution, recursive
// tree listing, and revision-pinned file resolve).
type rootFakeHF struct {
	mu          sync.Mutex
	token       string
	revision    string
	sha         string
	files       map[string][]byte
	resolveHits int
}

func (f *rootFakeHF) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	token, revision, sha := f.token, f.revision, f.sha
	files := map[string][]byte{}
	for p, b := range f.files {
		files[p] = append([]byte(nil), b...)
	}
	f.mu.Unlock()
	if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return
	}
	apiBase := "/api/datasets/acme/corpus"
	switch {
	case r.URL.Path == apiBase+"/revision/"+revision:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "acme/corpus", "sha": sha})
	case r.URL.Path == apiBase+"/tree/"+sha:
		type entry struct {
			Type string `json:"type"`
			Path string `json:"path"`
			Size int64  `json:"size"`
			OID  string `json:"oid"`
		}
		entries := make([]entry, 0, len(files))
		for p, b := range files {
			if !strings.HasPrefix(p, "data/") || strings.HasSuffix(p, ".tmp") {
				continue
			}
			sum := sha256.Sum256(b)
			entries = append(entries, entry{Type: "file", Path: p, Size: int64(len(b)), OID: hex.EncodeToString(sum[:20])})
		}
		// deterministic one-entry repo
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(entries)
	case strings.HasPrefix(r.URL.Path, "/datasets/acme/corpus/resolve/"+sha+"/"):
		rel := strings.TrimPrefix(r.URL.Path, "/datasets/acme/corpus/resolve/"+sha+"/")
		data, ok := files[rel]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"file not found"}`))
			return
		}
		f.mu.Lock()
		f.resolveHits++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		_, _ = w.Write(data)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}
}

func TestConnectorHuggingFaceAPIIngestionRestartAndRedaction(t *testing.T) {
	state := t.TempDir()
	data := []byte("hf-dataset-content")
	fake := &rootFakeHF{
		token:    "hf-api-token-SENTINEL-7001",
		revision: "v1.0.0",
		sha:      "0123456789abcdef0123456789abcdef01234567",
		files:    map[string][]byte{"data/rows.json": data, "data/ignore.tmp": []byte("tmp"), "other/skip.json": []byte("other")},
	}
	fakeSrv := httptest.NewServer(fake)
	defer fakeSrv.Close()

	d1 := newQuotaTestDaemon(state)
	h1 := d1.apiHandler()
	srv1 := httptest.NewServer(h1)
	c1 := client.New(strings.TrimPrefix(srv1.URL, "http://"))
	const secretName = "hf-api-token"
	if err := c1.CreateSecret(secretName, map[string]string{"token": fake.token}); err != nil {
		t.Fatalf("create token secret: %v", err)
	}
	decl := client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       "api-hf",
		Source: client.ConnectorSource{
			Type:              "huggingface",
			Endpoint:          fakeSrv.URL,
			RepoType:          "dataset",
			RepoID:            "acme/corpus",
			Revision:          "v1.0.0",
			Prefix:            "data",
			Include:           []string{"*.json"},
			Exclude:           []string{"*.tmp"},
			MaxObjectBytes:    1 << 20,
			AllowInsecureHTTP: true,
			Token:             &client.ConnectorSecretRef{SecretRef: secretName},
		},
		Target: client.ConnectorTarget{Repository: "hf-raw", Branch: "main", PathPrefix: "source"},
	}
	if _, err := c1.CreateConnector(decl); err != nil {
		t.Fatalf("create connector: %v", err)
	}
	info, err := c1.InspectConnector("api-hf")
	if err != nil || info.Definition.Source.RepoType != "dataset" || info.Definition.Source.RepoID != "acme/corpus" ||
		info.Definition.Source.Revision != "v1.0.0" || info.Definition.Source.Token == nil || info.Definition.Source.Token.SecretRef != secretName {
		t.Fatalf("inspect connector = %+v err=%v", info, err)
	}

	run1, err := c1.RunConnector("api-hf", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	if run1.State != "succeeded" || run1.TargetCommit == "" || run1.Counts.Added != 1 || run1.Counts.Bytes != int64(len(data)) {
		t.Fatalf("run1 = %+v", run1)
	}
	if got, err := c1.GetFile(run1.TargetCommit, "source/rows.json"); err != nil || string(got) != string(data) {
		t.Fatalf("materialized rows.json = %q err=%v", got, err)
	}
	manifestBytes, err := c1.GetFile(run1.TargetCommit, ".sandman/connector-manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m connectors.HuggingFaceManifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil || m.ResolvedRevision != fake.sha || m.RequestedRevision != "v1.0.0" || len(m.Items) != 1 || m.Items[0].Path != "rows.json" {
		t.Fatalf("manifest = %+v err=%v", m, err)
	}
	st, err := c1.ConnectorStatus("api-hf")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != run1.TargetCommit || len(st.Secrets) != 1 || !st.Secrets[0].Resolved {
		t.Fatalf("status = %+v err=%v", st, err)
	}
	if raw, _ := json.Marshal(st); strings.Contains(string(raw), fake.token) {
		t.Fatalf("status leaked token value: %s", raw)
	}
	if raw, _ := c1.GetFile(run1.TargetCommit, ".sandman/connector-manifest.json"); strings.Contains(string(raw), fake.token) {
		t.Fatalf("manifest leaked token value: %s", raw)
	}

	// Unchanged revision is a no-op with no additional file resolve GET.
	run2, err := c1.RunConnector("api-hf", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" || run2.Counts.Unchanged != 1 {
		t.Fatalf("run2 = %+v err=%v", run2, err)
	}
	fake.mu.Lock()
	hitsAfterNoop := fake.resolveHits
	fake.mu.Unlock()
	if hitsAfterNoop != 1 {
		t.Fatalf("resolve hits after no-op = %d, want 1", hitsAfterNoop)
	}

	// Restart over the same state resumes from the durable checkpoint.
	d1.stopConnectorScheduler()
	srv1.Close()
	d2 := newQuotaTestDaemon(state)
	h2 := d2.apiHandler()
	srv2 := httptest.NewServer(h2)
	defer srv2.Close()
	c2 := client.New(strings.TrimPrefix(srv2.URL, "http://"))
	st2, err := c2.ConnectorStatus("api-hf")
	if err != nil || st2.Checkpoint.CommittedHead != run1.TargetCommit {
		t.Fatalf("status after restart = %+v err=%v", st2, err)
	}
	run3, err := c2.RunConnector("api-hf", client.ConnectorRunRequest{})
	if err != nil || run3.State != "succeeded" || run3.TargetCommit != "" {
		t.Fatalf("post-restart no-op = %+v err=%v", run3, err)
	}
}
