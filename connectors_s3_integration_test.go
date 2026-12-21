package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/connectors"
)

// rootFakeS3 is a minimal unversioned S3-compatible server for daemon-level
// connector integration tests (ListObjectsV2 + object GET).
type rootFakeS3 struct {
	mu     sync.Mutex
	bucket string
	objs   map[string][]byte
}

func newRootFakeS3(bucket string) *rootFakeS3 {
	return &rootFakeS3{bucket: bucket, objs: map[string][]byte{}}
}

func (f *rootFakeS3) put(key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objs[key] = append([]byte(nil), data...)
}

func (f *rootFakeS3) del(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objs, key)
}

func rootETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

type rootListV2Response struct {
	XMLName     xml.Name         `xml:"ListBucketResult"`
	Xmlns       string           `xml:"xmlns,attr,omitempty"`
	Name        string           `xml:"Name"`
	Prefix      string           `xml:"Prefix"`
	KeyCount    int              `xml:"KeyCount"`
	IsTruncated bool             `xml:"IsTruncated"`
	Contents    []rootListObject `xml:"Contents"`
}

type rootListObject struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int    `xml:"Size"`
}

func (f *rootFakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Has("versioning") {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></VersioningConfiguration>`)
		return
	}
	if q.Get("list-type") == "2" {
		prefix := q.Get("prefix")
		f.mu.Lock()
		keys := make([]string, 0, len(f.objs))
		for k := range f.objs {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		resp := rootListV2Response{
			Xmlns:       "http://s3.amazonaws.com/doc/2006-03-01/",
			Name:        f.bucket,
			Prefix:      prefix,
			KeyCount:    len(keys),
			IsTruncated: false,
		}
		for _, k := range keys {
			data := f.objs[k]
			resp.Contents = append(resp.Contents, rootListObject{
				Key:          k,
				LastModified: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Format(time.RFC3339),
				ETag:         rootETag(data),
				Size:         len(data),
			})
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(resp)
		return
	}
	if r.Method == http.MethodGet {
		prefix := "/" + f.bucket + "/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, prefix)
		f.mu.Lock()
		data, ok := f.objs[key]
		f.mu.Unlock()
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`)
			return
		}
		w.Header().Set("ETag", rootETag(data))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
		return
	}
	http.NotFound(w, r)
}

func TestConnectorS3APIIngestionIncrementalAndRestart(t *testing.T) {
	state := t.TempDir()
	fake := newRootFakeS3("raw")
	fake.put("inbox/a.txt", []byte("alpha"))
	fake.put("inbox/b.txt", []byte("beta"))
	fakeSrv := httptest.NewServer(fake)
	defer fakeSrv.Close()

	d1 := newQuotaTestDaemon(state)
	h1 := d1.apiHandler()
	srv1 := httptest.NewServer(h1)
	c1 := client.New(strings.TrimPrefix(srv1.URL, "http://"))

	if err := c1.CreateSecret("s3-access", map[string]string{"accessKeyId": "api-test-access"}); err != nil {
		t.Fatalf("create access secret: %v", err)
	}
	if err := c1.CreateSecret("s3-secret", map[string]string{"secretAccessKey": "api-test-secret"}); err != nil {
		t.Fatalf("create secret secret: %v", err)
	}
	decl := client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       "api-s3",
		Source: client.ConnectorSource{
			Type:              "s3",
			Endpoint:          fakeSrv.URL,
			Region:            "us-east-1",
			Bucket:            "raw",
			Prefix:            "inbox/",
			PathStyle:         true,
			AllowInsecureHTTP: true,
			Versioning:        "disabled",
			OnDelete:          "delete",
			Credentials: &client.ConnectorS3Credentials{
				AccessKeyID:     &client.ConnectorSecretRef{SecretRef: "s3-access"},
				SecretAccessKey: &client.ConnectorSecretRef{SecretRef: "s3-secret"},
			},
		},
		Target: client.ConnectorTarget{Repository: "docs", Branch: "master", PathPrefix: "data"},
	}
	if _, err := c1.CreateConnector(decl); err != nil {
		t.Fatalf("create connector: %v", err)
	}

	run1, err := c1.RunConnector("api-s3", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	if run1.State != "succeeded" || run1.TargetCommit == "" || run1.Counts.Added != 2 {
		t.Fatalf("run1 = %+v", run1)
	}
	if data, err := c1.GetFile(run1.TargetCommit, "data/a.txt"); err != nil || string(data) != "alpha" {
		t.Fatalf("a file = %q err=%v", data, err)
	}
	manifestBytes, err := c1.GetFile(run1.TargetCommit, ".sandman/connector-manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m connectors.S3Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil || len(m.Items) != 2 {
		t.Fatalf("manifest = %+v err=%v", m, err)
	}

	// Unchanged source: no new revision is published.
	run2, err := c1.RunConnector("api-s3", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" {
		t.Fatalf("run2 = %+v err=%v", run2, err)
	}

	// Incremental update: change a, add c, delete b.
	fake.put("inbox/a.txt", []byte("alpha-v2"))
	fake.del("inbox/b.txt")
	fake.put("inbox/c.txt", []byte("gamma"))
	run3, err := c1.RunConnector("api-s3", client.ConnectorRunRequest{})
	if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" {
		t.Fatalf("run3 = %+v err=%v", run3, err)
	}
	if run3.Counts.Modified != 1 || run3.Counts.Added != 1 || run3.Counts.Deleted != 1 {
		t.Fatalf("run3 counts = %+v", run3.Counts)
	}
	if cm, err := c1.InspectCommit(run3.TargetCommit); err != nil || cm.ParentID != run1.TargetCommit {
		t.Fatalf("run3 commit parent = %+v err=%v, want %q", cm, err, run1.TargetCommit)
	}
	if a, err := c1.GetFile(run3.TargetCommit, "data/a.txt"); err != nil || string(a) != "alpha-v2" {
		t.Fatalf("updated a = %q err=%v", a, err)
	}
	if c, err := c1.GetFile(run3.TargetCommit, "data/c.txt"); err != nil || string(c) != "gamma" {
		t.Fatalf("added c = %q err=%v", c, err)
	}
	if _, err := c1.GetFile(run3.TargetCommit, "data/b.txt"); err == nil {
		t.Fatalf("deleted b is still readable")
	}
	if st, err := c1.ConnectorStatus("api-s3"); err != nil || st.Checkpoint.CommittedHead != run3.TargetCommit {
		t.Fatalf("status = %+v err=%v", st, err)
	}

	// Restart: a fresh daemon over the same state resumes from the durable
	// checkpoint and publishes only the next incremental revision.
	d1.stopConnectorScheduler()
	srv1.Close()
	d2 := newQuotaTestDaemon(state)
	h2 := d2.apiHandler()
	srv2 := httptest.NewServer(h2)
	defer func() {
		d2.stopConnectorScheduler()
		srv2.Close()
	}()
	c2 := client.New(strings.TrimPrefix(srv2.URL, "http://"))
	st, err := c2.ConnectorStatus("api-s3")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != run3.TargetCommit {
		t.Fatalf("status after restart = %+v err=%v", st, err)
	}
	fake.put("inbox/a.txt", []byte("alpha-v3"))
	run4, err := c2.RunConnector("api-s3", client.ConnectorRunRequest{})
	if err != nil || run4.State != "succeeded" || run4.TargetCommit == "" {
		t.Fatalf("run4 = %+v err=%v", run4, err)
	}
	if run4.Counts.Modified != 1 || run4.Counts.Unchanged != 1 || run4.Counts.Added != 0 || run4.Counts.Deleted != 0 {
		t.Fatalf("run4 counts = %+v", run4.Counts)
	}
	if cm, err := c2.InspectCommit(run4.TargetCommit); err != nil || cm.ParentID != run3.TargetCommit {
		t.Fatalf("run4 parent = %+v err=%v, want %q", cm, err, run3.TargetCommit)
	}
	if a, err := c2.GetFile(run4.TargetCommit, "data/a.txt"); err != nil || string(a) != "alpha-v3" {
		t.Fatalf("post-restart a = %q err=%v", a, err)
	}
}
