package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cachepkg "sandman/internal/cache"
	"sandman/internal/execution"
	"sandman/internal/worker"
)

func testCache(t *testing.T, maxBytes int64) (*cachepkg.Cache, string) {
	t.Helper()
	dir := t.TempDir()
	c, err := cachepkg.Open(cachepkg.Config{Dir: dir, MaxBytes: maxBytes})
	if err != nil {
		t.Fatal(err)
	}
	return c, dir
}

// TestWorkerCacheHitAvoidsTransfer verifies the core locality property: when
// the control plane knows the worker holds the input digest, the request
// carries only a digest reference (no content bytes), and the worker
// verifies the cached content against the digest and produces the same
// output as a full shipment.
func TestWorkerCacheHitAvoidsTransfer(t *testing.T) {
	c, _ := testCache(t, 1<<20)
	payload := []byte("input-file-content-that-should-not-cross-the-wire")
	digest := cachepkg.Digest(payload)
	if stored, err := c.Put(digest, payload); err != nil || !stored {
		t.Fatalf("preload cache: %v, %v", stored, err)
	}

	// Cache-aware shipping with a host that advertised the digest produces
	// a digest-only reference.
	host := &execHost{Name: "w", CacheEnabled: true, CacheDigests: []string{digest}}
	sf := cacheShipFile("f.txt", payload, host, true)
	if !sf.CacheRef || sf.Digest != digest || len(sf.Data) != 0 {
		t.Fatalf("cacheShipFile = %+v, want digest-only CacheRef", sf)
	}
	req := execution.ExecRequest{
		Cname: "sandman-cache-hit",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "f.txt", Digest: digest, CacheRef: true}}}},
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(`"data"`)) || bytes.Contains(body, payload) {
		t.Fatalf("cache-hit request carried file bytes: %s", body)
	}

	httpReq := httptest.NewRequest(http.MethodPost, "/exec", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	workerExecHandler("", worker.Executor{Name: "worker-1", Cache: c})(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("exec status = %d: %s", rec.Code, rec.Body.String())
	}
	var res execution.ExecResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Error != "" || res.PrimaryCode != 0 {
		t.Fatalf("exec result = %+v", res)
	}
	if len(res.Outputs) != 1 || res.Outputs[0].Path != "f.txt" || !bytes.Equal(res.Outputs[0].Data, payload) {
		t.Fatalf("outputs = %+v, want copied cached payload", res.Outputs)
	}
	st := c.Stats()
	if st.Hits != 1 || st.Misses != 0 || st.Corruptions != 0 {
		t.Fatalf("cache stats = %+v, want one verified hit", st)
	}
}

// TestWorkerCacheCorruptionMissesAndFallsBack verifies that a corrupted
// entry is discarded and reported as a miss (never served), and that the
// control-plane retry with full bytes succeeds and repopulates the cache.
func TestWorkerCacheCorruptionMissesAndFallsBack(t *testing.T) {
	c, dir := testCache(t, 1<<20)
	payload := []byte("original input bytes")
	digest := cachepkg.Digest(payload)
	if _, err := c.Put(digest, payload); err != nil {
		t.Fatal(err)
	}
	// Tamper with the stored object: same name, wrong content.
	if err := os.WriteFile(filepath.Join(dir, "objects", digest), []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	missReq := execution.ExecRequest{
		Cname: "sandman-cache-corrupt",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "f.txt", Digest: digest, CacheRef: true}}}},
	}
	res := worker.Executor{Name: "worker-1", Cache: c}.Run(context.Background(), missReq, nil)
	if len(res.MissingInputs) != 1 || res.MissingInputs[0] != digest {
		t.Fatalf("MissingInputs = %v, want [%s]", res.MissingInputs, digest)
	}
	if len(res.Outputs) != 0 {
		t.Fatalf("corrupted cache produced outputs: %+v", res.Outputs)
	}
	if st := c.Stats(); st.Corruptions != 1 || st.Entries != 0 {
		t.Fatalf("stats after corruption = %+v", st)
	}

	// The control plane sees a cache miss through execOnHost and retries
	// with full bytes, which digest-check and repopulate the cache.
	srv := httptest.NewServer(workerExecHandler("", worker.Executor{Name: "worker-1", Cache: c}))
	defer srv.Close()
	h := &execHost{Name: "w", Addr: strings.TrimPrefix(srv.URL, "http://")}
	d := &daemon{}
	if _, err := d.execOnHost(context.Background(), h, missReq); err == nil {
		t.Fatal("execOnHost did not report cache miss")
	} else if digs, ok := isCacheMissError(err); !ok || len(digs) != 1 || digs[0] != digest {
		t.Fatalf("execOnHost error = %v, want cache miss for %s", err, digest)
	}
	fullReq := execution.ExecRequest{
		Cname: "sandman-cache-retry",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "f.txt", Data: payload, Digest: digest}}}},
	}
	res, err := d.execOnHost(context.Background(), h, fullReq)
	if err != nil {
		t.Fatalf("retry with full bytes: %v", err)
	}
	if res.Error != "" || res.PrimaryCode != 0 || len(res.Outputs) != 1 || !bytes.Equal(res.Outputs[0].Data, payload) {
		t.Fatalf("retry result = %+v", res)
	}
	if !c.Contains(digest) {
		t.Fatal("full shipment did not repopulate cache")
	}
}

func TestWorkerRejectsDigestMismatchOnFullShipment(t *testing.T) {
	c, _ := testCache(t, 1<<20)
	data := []byte("actual bytes")
	req := execution.ExecRequest{
		Cname: "sandman-cache-mismatch",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{
			Path:   "f.txt",
			Data:   data,
			Digest: cachepkg.Digest([]byte("different bytes")),
		}}}},
	}
	res := worker.Executor{Name: "worker-1", Cache: c}.Run(context.Background(), req, nil)
	if res.Error == "" || !strings.Contains(res.Error, "digest mismatch") {
		t.Fatalf("result = %+v, want digest mismatch error", res)
	}
	if c.Stats().Entries != 0 {
		t.Fatalf("mismatched content was cached: %+v", c.Stats())
	}
}

// TestWorkerCacheDisabledBehavior verifies that an unconfigured worker
// behaves exactly as before: full shipments are materialized, no cache is
// created, and a digest-only reference (which a cache-aware control plane
// will never send to an uncached worker) fails closed instead of silently
// materializing an empty file.
func TestWorkerCacheDisabledBehavior(t *testing.T) {
	if c, err := worker.OpenCache("", 0, 0); c != nil || err != nil {
		t.Fatalf("worker.OpenCache(\"\") = %v, %v; want nil, nil", c, err)
	}
	data := []byte("plain shipment")
	res := worker.Executor{Name: "worker-1"}.Run(context.Background(), execution.ExecRequest{
		Cname: "sandman-no-cache",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "f.txt", Data: data, Digest: cachepkg.Digest(data)}}}},
	}, nil)
	if res.Error != "" || res.PrimaryCode != 0 || len(res.Outputs) != 1 || !bytes.Equal(res.Outputs[0].Data, data) {
		t.Fatalf("disabled-cache full shipment = %+v", res)
	}
	// No cache configured: a reference cannot be resolved; fail closed.
	res = worker.Executor{Name: "worker-1"}.Run(context.Background(), execution.ExecRequest{
		Cname: "sandman-no-cache-ref",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "f.txt", Digest: cachepkg.Digest(data), CacheRef: true}}}},
	}, nil)
	if len(res.MissingInputs) != 1 || len(res.Outputs) != 0 {
		t.Fatalf("disabled-cache cache ref = %+v, want missing input", res)
	}
	// A host that does not advertise caching still receives full bytes.
	host := &execHost{Name: "w"}
	sf := cacheShipFile("f.txt", data, host, true)
	if sf.CacheRef || !bytes.Equal(sf.Data, data) {
		t.Fatalf("disabled host shipping = %+v, want full data", sf)
	}
}

func TestCacheReportUntrustedAndMetricsRedaction(t *testing.T) {
	r := newHostRegistry(30 * time.Second)
	r.register("w", "127.0.0.1:1", []string{"zone"}, nil)
	digest := cachepkg.Digest([]byte("x"))
	d := &daemon{hosts: r, workerToken: "secret"}
	body, _ := json.Marshal(hostCacheReport{Name: "w", Enabled: true, Digests: []string{digest}})

	// Unauthenticated report is rejected and leaves cache state untouched.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts/cache", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	if err := d.reportHostCacheH(rec, req); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}
	if host, _, _ := r.pickAndReserve("zone", 0); host.CacheEnabled {
		t.Fatalf("unauthenticated report mutated cache state: %+v", host)
	}

	// Authenticated report with a bad digest is filtered; counters update.
	report := hostCacheReport{
		Name: "w", Enabled: true,
		Digests: []string{digest, "not-a-digest", digest},
		Hits:    7, Misses: 2, BytesSaved: 1234, Evictions: 1, EvictedBytes: 99, Corruptions: 3,
		Entries: 4, Bytes: 4096, MaxBytes: 8192,
	}
	body, _ = json.Marshal(report)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/hosts/cache", bytes.NewReader(body))
	req.Header.Set("X-Sandman-Worker-Token", "secret")
	rec = httptest.NewRecorder()
	if err := d.reportHostCacheH(rec, req); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated status = %d: %s", rec.Code, rec.Body.String())
	}
	var buf bytes.Buffer
	d.emitCacheMetrics(&buf)
	out := buf.String()
	for _, want := range []string{
		"sandman_worker_cache_enabled_hosts 1",
		"sandman_worker_cache_hits_total 7",
		"sandman_worker_cache_misses_total 2",
		"sandman_worker_cache_bytes_saved_total 1234",
		"sandman_worker_cache_evictions_total 1",
		"sandman_worker_cache_corruptions_total 3",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, digest) || strings.Contains(out, "127.0.0.1") || strings.Contains(out, "w\"") {
		t.Fatalf("metrics leaked digest/address/host label:\n%s", out)
	}

	// A heartbeat refresh preserves cache state; a disabled report clears it.
	r.register("w", "127.0.0.1:1", []string{"zone"}, nil)
	host, gpus, ok := r.pickAndReserveFor("zone", 0, []string{digest})
	if !ok || !host.CacheEnabled || len(gpus) != 0 {
		t.Fatalf("heartbeat lost cache state: %+v", host)
	}
	if _, ok := r.reportCache(hostCacheReport{Name: "w", Enabled: false}); !ok {
		t.Fatal("reportCache for registered host failed")
	}
	if h, _, _ := r.pickAndReserve("zone", 0); h.CacheEnabled || len(h.CacheDigests) != 0 {
		t.Fatalf("disabled report did not clear cache state: %+v", h)
	}
	// Unknown host reports are rejected.
	if _, ok := r.reportCache(hostCacheReport{Name: "missing", Enabled: true}); ok {
		t.Fatal("reportCache accepted unknown host")
	}
}

func TestReportHostCacheWire(t *testing.T) {
	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		gotBody = buf.Bytes()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	digest := cachepkg.Digest([]byte("abc"))
	err := reportHostCache(srv.URL, "worker-1", hostCacheReport{Enabled: true, Digests: []string{digest}, Hits: 1}, authConfig{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/hosts/cache" {
		t.Fatalf("report path = %q", gotPath)
	}
	var rep hostCacheReport
	if err := json.Unmarshal(gotBody, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Name != "worker-1" || !rep.Enabled || len(rep.Digests) != 1 || rep.Digests[0] != digest {
		t.Fatalf("wire report = %+v", rep)
	}
	if strings.Contains(string(gotBody), "objects") || strings.Contains(string(gotBody), "/") {
		t.Fatalf("cache report leaked a path: %s", gotBody)
	}
}
