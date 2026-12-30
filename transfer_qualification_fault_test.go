package main

// Bounded deterministic transfer qualification scenarios for failure,
// cancellation, fairness, cache reclamation, and disk-pressure recovery.
//
// The scenarios use the production HTTP streaming upload/download routes,
// the real store and retention engines, the worker streaming materialization
// path, and the content-addressed worker cache. Faults are injected with
// gates/readers/writers and the existing filesystem fault harness instead of
// sleeps or external infrastructure, so each scenario is bounded, repeatable,
// and safe for the default `go test .` gate. Heavier full-size transfer
// qualification remains the opt-in benchmarks in
// transfer_qualification_bench_test.go (see docs/contributing/benchmarks.md).

import (
	"bytes"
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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sandman/client"
	cachepkg "sandman/internal/cache"
	"sandman/internal/execution"
	"sandman/internal/worker"
)

const qualStageBufferLimit = 64 * 1024

func qualTestDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type qualTransferServer struct {
	t     *testing.T
	state string
	d     *daemon
	h     http.Handler
	srv   *httptest.Server
	c     *client.Client
}

func newQualTransferServer(t *testing.T) *qualTransferServer {
	t.Helper()
	state := t.TempDir()
	d := newBenchDaemon(state)
	h := d.apiHandler()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &qualTransferServer{
		t:     t,
		state: state,
		d:     d,
		h:     h,
		srv:   srv,
		c:     client.New(strings.TrimPrefix(srv.URL, "http://")),
	}
}

func (q *qualTransferServer) startCommit(repo string) client.Commit {
	q.t.Helper()
	if err := q.c.CreateRepo(repo); err != nil {
		q.t.Fatalf("create repo %s: %v", repo, err)
	}
	cm, err := q.c.StartCommit(repo, "master", "")
	if err != nil {
		q.t.Fatalf("start commit %s: %v", repo, err)
	}
	return cm
}

func (q *qualTransferServer) upload(commitID, path string, data []byte) *client.UploadResult {
	q.t.Helper()
	size := int64(len(data))
	res, err := q.c.StreamUpload(commitID, path, bytes.NewReader(data), &client.StreamUploadOptions{Size: &size})
	if err != nil {
		q.t.Fatalf("upload %s: %v", path, err)
	}
	if res.Size != size || res.SHA256 != qualTestDigest(data) {
		q.t.Fatalf("upload %s identity = %d/%s, want %d/%s", path, res.Size, res.SHA256, size, qualTestDigest(data))
	}
	return res
}

type qualStagingFile struct {
	name string
	size int64
}

func qualStagingFiles(state string) []qualStagingFile {
	dir := filepath.Join(state, ".tmp-uploads")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]qualStagingFile, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, qualStagingFile{name: e.Name(), size: info.Size()})
	}
	return out
}

func qualStagingBytes(state string) int64 {
	var total int64
	for _, f := range qualStagingFiles(state) {
		total += f.size
	}
	return total
}

func qualWaitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// qualGatedBodyReader supplies one initial chunk, then blocks every later
// read until gate closes. It records the largest buffer the consumer asked
// for so a streaming server path can be checked for bounded reads.
type qualGatedBodyReader struct {
	data         []byte
	firstChunk   int
	gate         <-chan struct{}
	ctx          context.Context
	mu           sync.Mutex
	off          int
	calls        int
	maxRequested int
	firstRead    chan struct{}
	blocked      chan struct{}
	firstOnce    sync.Once
	blockedOnce  sync.Once
	closed       bool
}

func newQualGatedBodyReader(data []byte, firstChunk int, gate <-chan struct{}, ctx context.Context) *qualGatedBodyReader {
	if ctx == nil {
		ctx = context.Background()
	}
	return &qualGatedBodyReader{
		data: data, firstChunk: firstChunk, gate: gate, ctx: ctx,
		firstRead: make(chan struct{}), blocked: make(chan struct{}),
	}
}

func (r *qualGatedBodyReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	r.calls++
	if len(p) > r.maxRequested {
		r.maxRequested = len(p)
	}
	call := r.calls
	r.mu.Unlock()
	if call == 1 {
		n := r.firstChunk
		if n <= 0 || n > len(r.data) {
			n = len(r.data)
		}
		if n > len(p) {
			n = len(p)
		}
		copy(p, r.data[:n])
		r.mu.Lock()
		r.off = n
		r.mu.Unlock()
		r.firstOnce.Do(func() { close(r.firstRead) })
		return n, nil
	}
	r.blockedOnce.Do(func() { close(r.blocked) })
	select {
	case <-r.gate:
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	}
	r.mu.Lock()
	off := r.off
	r.mu.Unlock()
	if off >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[off:])
	r.mu.Lock()
	r.off += n
	r.mu.Unlock()
	return n, nil
}

func (r *qualGatedBodyReader) Close() error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	return nil
}

func (r *qualGatedBodyReader) maxRead() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maxRequested
}

// qualGatedWriter blocks on the Nth Write (1-based) until gate closes, then
// records every byte written. It models downstream backpressure on a
// streaming HTTP response without buffering the whole body.
type qualGatedWriter struct {
	header    http.Header
	mu        sync.Mutex
	status    int
	blockAt   int
	gate      <-chan struct{}
	blocked   chan struct{}
	blockOnce sync.Once
	writes    int
	maxWrite  int
	total     int64
	body      bytes.Buffer
}

func newQualGatedWriter(blockAt int, gate <-chan struct{}) *qualGatedWriter {
	return &qualGatedWriter{
		header: http.Header{}, blockAt: blockAt, gate: gate,
		blocked: make(chan struct{}),
	}
}

func (w *qualGatedWriter) Header() http.Header { return w.header }

func (w *qualGatedWriter) WriteHeader(code int) {
	w.mu.Lock()
	w.status = code
	w.mu.Unlock()
}

func (w *qualGatedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.writes++
	writeIdx := w.writes
	if len(p) > w.maxWrite {
		w.maxWrite = len(p)
	}
	w.mu.Unlock()
	if w.blockAt > 0 && writeIdx == w.blockAt {
		w.blockOnce.Do(func() { close(w.blocked) })
		<-w.gate
	}
	w.mu.Lock()
	w.body.Write(p)
	w.total += int64(len(p))
	w.mu.Unlock()
	return len(p), nil
}

func (w *qualGatedWriter) Writes() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

func (w *qualGatedWriter) MaxWrite() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.maxWrite
}

func (w *qualGatedWriter) Status() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func (w *qualGatedWriter) BodyCopy() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.body.Bytes()...)
}

type qualStaticPartFetcher struct {
	parts map[string][]byte
	calls atomic.Int64
}

func (f *qualStaticPartFetcher) FetchPart(_ context.Context, digest string, w io.Writer) error {
	f.calls.Add(1)
	data, ok := f.parts[digest]
	if !ok {
		return fmt.Errorf("missing part %s", digest)
	}
	_, err := w.Write(data)
	return err
}

func newQualGatedObjectServer(t *testing.T, digest string, data []byte, prefix int) (*httptest.Server, <-chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{})
	releaseCh := make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	if prefix <= 0 || prefix >= len(data) {
		prefix = len(data) / 4
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/objects/"+digest {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		if _, err := w.Write(data[:prefix]); err != nil {
			return
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		startedOnce.Do(func() { close(started) })
		select {
		case <-releaseCh:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(data[prefix:])
	}))
	t.Cleanup(func() {
		release()
		srv.Close()
	})
	return srv, started, release
}

func qualWaitResult[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

// TestTransferQualificationWorkerInterruption covers both graceful worker
// interruption (drain during an in-flight streaming input download) and
// abrupt interruption (canceled download mid-stream): partial inputs and
// temp files are cleaned up, new work is rejected while draining, and a
// retry materializes and caches the exact input.
func TestTransferQualificationWorkerInterruption(t *testing.T) {
	t.Run("graceful-drain-in-flight-streaming-input", func(t *testing.T) {
		payload := qualSmallFilePayload(41, 64<<10)
		digest := qualTestDigest(payload)
		part := execution.ShipPart{Digest: digest, Size: int64(len(payload))}
		sf := execution.ShipFile{Path: "input.bin", Digest: digest, Size: int64(len(payload)), Parts: []execution.ShipPart{part}}

		fake, started, release := newQualGatedObjectServer(t, digest, payload, 16<<10)
		dl := worker.NewDownloader(fake.URL, nil)
		cacheDir := t.TempDir()
		cache, err := cachepkg.Open(cachepkg.Config{Dir: cacheDir, MaxBytes: 1 << 20})
		if err != nil {
			t.Fatalf("open worker cache: %v", err)
		}
		tracker := worker.NewTracker()
		workerSrv := httptest.NewServer(worker.Executor{Name: "worker-a", Cache: cache, Downloader: dl, Tracker: tracker})
		t.Cleanup(workerSrv.Close)

		body, err := json.Marshal(execution.ExecRequest{
			Cname: "qual-drain",
			Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{sf}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		type execResponse struct {
			status int
			body   []byte
			err    error
		}
		resultCh := make(chan execResponse, 1)
		go func() {
			hc := &http.Client{Timeout: 10 * time.Second}
			resp, err := hc.Post(workerSrv.URL+"/exec", "application/json", bytes.NewReader(body))
			if err != nil {
				resultCh <- execResponse{err: err}
				return
			}
			defer resp.Body.Close()
			b, rerr := io.ReadAll(resp.Body)
			resultCh <- execResponse{status: resp.StatusCode, body: b, err: rerr}
		}()

		<-started
		qualWaitFor(t, 5*time.Second, "worker request tracked in-flight", func() bool {
			active, _ := tracker.Snapshot()
			return active == 1
		})
		tracker.BeginDrain()

		req2, err := http.NewRequest(http.MethodPost, workerSrv.URL+"/exec", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp2, err := (&http.Client{Timeout: 5 * time.Second}).Do(req2)
		if err != nil {
			t.Fatalf("draining rejection request: %v", err)
		}
		drainingBody, _ := io.ReadAll(resp2.Body)
		resp2.Body.Close()
		if resp2.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(drainingBody), "worker_draining") {
			t.Fatalf("new work during drain = %d %s, want 503 worker_draining", resp2.StatusCode, drainingBody)
		}

		release()
		first := qualWaitResult(t, "in-flight exec completion", resultCh)
		if first.err != nil || first.status != http.StatusOK {
			t.Fatalf("in-flight exec = status %d err %v body %s", first.status, first.err, first.body)
		}
		var res execution.ExecResult
		if err := json.Unmarshal(first.body, &res); err != nil {
			t.Fatalf("decode exec result: %v (%s)", err, first.body)
		}
		if res.Error != "" || res.PrimaryCode != 0 || len(res.Outputs) != 1 ||
			res.Outputs[0].Path != "input.bin" || !bytes.Equal(res.Outputs[0].Data, payload) {
			t.Fatalf("in-flight exec result = %+v", res)
		}
		if !cache.Contains(digest) {
			t.Fatal("completed streaming input was not cached")
		}
		if leftovers := qualCacheTempFiles(cacheDir); len(leftovers) != 0 {
			t.Fatalf("cache left temp files after transfer: %v", leftovers)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !tracker.Wait(ctx) {
			t.Fatal("worker tracker did not drain after in-flight transfer completed")
		}
		t.Logf("observed worker drain: in-flight bytes=%d output_bytes=%d cache_entries=%d new_work_status=%d",
			len(payload), len(res.Outputs[0].Data), cache.Stats().Entries, resp2.StatusCode)
	})

	t.Run("abrupt-interruption-cleans-partial-and-retries", func(t *testing.T) {
		payload := qualSmallFilePayload(42, 64<<10)
		digest := qualTestDigest(payload)
		part := execution.ShipPart{Digest: digest, Size: int64(len(payload))}
		sf := execution.ShipFile{Path: "input.bin", Digest: digest, Size: int64(len(payload)), Parts: []execution.ShipPart{part}}

		fake, started, release := newQualGatedObjectServer(t, digest, payload, 16<<10)
		defer release()
		dl := worker.NewDownloader(fake.URL, nil)
		cacheDir := t.TempDir()
		cache, err := cachepkg.Open(cachepkg.Config{Dir: cacheDir, MaxBytes: 1 << 20})
		if err != nil {
			t.Fatalf("open worker cache: %v", err)
		}
		dstDir := filepath.Join(t.TempDir(), "nested")
		dst := filepath.Join(dstDir, "input.bin")
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			missing, merr := worker.MaterializeFile(dst, sf, worker.InputOptions{
				Context: ctx, Cache: cache, Fetcher: dl, NodeName: "worker-a",
			})
			if merr == nil && missing {
				merr = errors.New("unexpected cache miss")
			}
			errCh <- merr
		}()
		<-started
		cancel()
		interruptErr := qualWaitResult(t, "interrupted materialization", errCh)
		if interruptErr == nil {
			t.Fatal("interrupted materialization succeeded")
		}
		if _, err := os.Stat(dst); !os.IsNotExist(err) {
			t.Fatalf("interrupted materialization left destination: %v", err)
		}
		if entries, err := os.ReadDir(dstDir); err != nil || len(entries) != 0 {
			t.Fatalf("interrupted materialization left scratch entries=%v err=%v", entries, err)
		}
		if st := cache.Stats(); st.Entries != 0 {
			t.Fatalf("interrupted materialization cached partial content: %+v", st)
		}
		if leftovers := qualCacheTempFiles(cacheDir); len(leftovers) != 0 {
			t.Fatalf("cache left temp files after interruption: %v", leftovers)
		}

		// Retry with the complete part stream; the materialized destination
		// and cache entry are exact.
		fetcher := &qualStaticPartFetcher{parts: map[string][]byte{digest: payload}}
		missing, err := worker.MaterializeFile(dst, sf, worker.InputOptions{
			Context: context.Background(), Cache: cache, Fetcher: fetcher, NodeName: "worker-a",
		})
		if err != nil || missing {
			t.Fatalf("retry materialize = missing=%t err=%v", missing, err)
		}
		got, err := os.ReadFile(dst)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("retried destination mismatch: len=%d err=%v", len(got), err)
		}
		if !cache.Contains(digest) || cache.Stats().Entries != 1 {
			t.Fatalf("retry cache state = %+v", cache.Stats())
		}
		if entries, err := os.ReadDir(dstDir); err != nil || len(entries) != 1 || entries[0].Name() != "input.bin" {
			t.Fatalf("retry destination dir entries=%v err=%v", entries, err)
		}
		t.Logf("observed worker interruption: error=%q destination_residue=0 cache_temp_residue=0 retry_bytes=%d cache_entries=%d",
			interruptErr, len(got), cache.Stats().Entries)
	})
}

func qualCacheTempFiles(cacheDir string) []string {
	entries, err := os.ReadDir(filepath.Join(cacheDir, "objects"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// TestTransferQualificationSlowNetwork throttles a production StreamUpload
// with the client rate limiter, holds progress until fast transfers complete
// while the slow upload is in flight, and verifies staging, identity, and
// cleanup after the slow transfer finishes.
func TestTransferQualificationSlowNetwork(t *testing.T) {
	q := newQualTransferServer(t)
	cm := q.startCommit("slow-network")
	seed := qualSmallFilePayload(51, 4<<10)
	q.upload(cm.ID, "seed.bin", seed)

	payload := qualSmallFilePayload(52, 24<<10)
	const rate = int64(96 << 10)
	hold := make(chan struct{})
	var holdOnce sync.Once
	releaseHold := func() { holdOnce.Do(func() { close(hold) }) }
	defer releaseHold()
	held := make(chan struct{})
	var heldOnce sync.Once

	var progressMu sync.Mutex
	var progress []int64
	type slowResult struct {
		res *client.UploadResult
		err error
	}
	slowCh := make(chan slowResult, 1)
	start := time.Now()
	go func() {
		size := int64(len(payload))
		res, err := q.c.StreamUpload(cm.ID, "slow.bin", bytes.NewReader(payload), &client.StreamUploadOptions{
			Size:              &size,
			MaxBytesPerSecond: rate,
			Progress: func(sent, total int64) {
				progressMu.Lock()
				progress = append(progress, sent)
				progressMu.Unlock()
				if sent >= 4<<10 {
					heldOnce.Do(func() { close(held) })
					<-hold
				}
			},
		})
		slowCh <- slowResult{res: res, err: err}
	}()

	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("slow upload never reached the progress hold")
	}

	// Fast transfers on the same daemon complete while the slow upload is
	// stalled mid-body (no global transfer or store lock is held).
	fastStart := time.Now()
	fastPayload := qualSmallFilePayload(53, 2<<10)
	fastRes := q.upload(cm.ID, "fast.bin", fastPayload)
	gotSeed, err := q.c.GetFile(cm.ID, "seed.bin")
	if err != nil || !bytes.Equal(gotSeed, seed) {
		t.Fatalf("fast read during slow upload: len=%d err=%v", len(gotSeed), err)
	}
	fastDur := time.Since(fastStart)
	if fastRes.Size != int64(len(fastPayload)) {
		t.Fatalf("fast upload size = %d, want %d", fastRes.Size, len(fastPayload))
	}
	select {
	case r := <-slowCh:
		t.Fatalf("slow upload finished while held: res=%+v err=%v", r.res, r.err)
	default:
	}
	staging := qualStagingFiles(q.state)
	var stagedBytes int64
	for _, f := range staging {
		stagedBytes += f.size
	}
	if len(staging) != 1 || stagedBytes <= 0 || stagedBytes >= int64(len(payload)) {
		t.Fatalf("staging during slow upload = %+v (bytes=%d, payload=%d)", staging, stagedBytes, len(payload))
	}

	releaseHold()
	slow := qualWaitResult(t, "slow upload completion", slowCh)
	elapsed := time.Since(start)
	if slow.err != nil {
		t.Fatalf("slow upload failed: %v", slow.err)
	}
	if slow.res.Size != int64(len(payload)) || slow.res.SHA256 != qualTestDigest(payload) {
		t.Fatalf("slow upload identity = %+v, want size=%d sha=%s", slow.res, len(payload), qualTestDigest(payload))
	}
	if elapsed < 100*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("rate-limited upload elapsed %s outside expected bounded range", elapsed)
	}
	gotSlow, err := q.c.GetFile(cm.ID, "slow.bin")
	if err != nil || !bytes.Equal(gotSlow, payload) {
		t.Fatalf("slow content round-trip len=%d err=%v", len(gotSlow), err)
	}
	if staging := qualStagingFiles(q.state); len(staging) != 0 {
		t.Fatalf("staging residue after slow upload: %+v", staging)
	}
	progressMu.Lock()
	samples := append([]int64(nil), progress...)
	progressMu.Unlock()
	if len(samples) == 0 || samples[len(samples)-1] != int64(len(payload)) {
		t.Fatalf("progress samples = %v, want final %d", samples, len(payload))
	}
	for i := 1; i < len(samples); i++ {
		if samples[i] < samples[i-1] {
			t.Fatalf("progress not monotonic: %v", samples)
		}
	}
	t.Logf("observed slow network: payload_bytes=%d rate_bytes_s=%d elapsed=%s fast_ops=%s staged_during_stall=%d progress_samples=%d",
		len(payload), rate, elapsed.Round(time.Millisecond), fastDur.Round(time.Millisecond), stagedBytes, len(samples))
}

// TestTransferQualificationBackpressure holds a streaming upload source and a
// streaming download sink to verify bounded chunk sizes, backpressure without
// full-body buffering, concurrent progress, and exact resume.
func TestTransferQualificationBackpressure(t *testing.T) {
	t.Run("upload-bounded-read-and-resume", func(t *testing.T) {
		q := newQualTransferServer(t)
		cm := q.startCommit("backpressure-upload")
		payload := qualSmallFilePayload(61, 256<<10)
		gate := make(chan struct{})
		var gateOnce sync.Once
		releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
		defer releaseGate()

		body := newQualGatedBodyReader(payload, 32<<10, gate, context.Background())
		req := httptest.NewRequest(http.MethodPut, "/api/v1/commits/"+cm.ID+"/files/pushed.bin", body)
		req.Body = body
		req.ContentLength = int64(len(payload))
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			q.h.ServeHTTP(rec, req)
			close(done)
		}()
		qualWaitResult(t, "first upload read", body.firstRead)
		qualWaitResult(t, "upload backpressure", body.blocked)
		select {
		case <-done:
			t.Fatal("upload handler completed while source was still blocked")
		default:
		}
		staging := qualStagingFiles(q.state)
		if len(staging) != 1 || staging[0].size != 32<<10 {
			t.Fatalf("staged partial upload = %+v, want one 32 KiB temp", staging)
		}
		// A fast operation still succeeds while the upload is backpressured.
		if got, err := q.c.GetFile(cm.ID, "pushed.bin"); err == nil && len(got) != 0 {
			t.Fatalf("partial upload became visible before completion: %d bytes", len(got))
		}

		releaseGate()
		qualWaitResult(t, "backpressured upload completion", done)
		if rec.Code != http.StatusOK {
			t.Fatalf("backpressured upload status = %d body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Content-SHA256") != qualTestDigest(payload) ||
			rec.Header().Get("X-Content-Size") != fmt.Sprint(len(payload)) {
			t.Fatalf("backpressured upload identity headers = %v", rec.Header())
		}
		if maxRead := body.maxRead(); maxRead > qualStageBufferLimit {
			t.Fatalf("upload requested %d-byte read buffer, want <= %d", maxRead, qualStageBufferLimit)
		}
		got, err := q.c.GetFile(cm.ID, "pushed.bin")
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("backpressured upload round-trip len=%d err=%v", len(got), err)
		}
		if staging := qualStagingFiles(q.state); len(staging) != 0 {
			t.Fatalf("staging residue after backpressured upload: %+v", staging)
		}
		t.Logf("observed upload backpressure: staged_bytes=%d max_read_buffer=%d payload_bytes=%d handlers_blocked=1",
			staging[0].size, body.maxRead(), len(payload))
	})

	t.Run("download-bounded-write-and-resume", func(t *testing.T) {
		q := newQualTransferServer(t)
		cm := q.startCommit("backpressure-download")
		payload := qualSmallFilePayload(62, 512<<10)
		q.upload(cm.ID, "blob.bin", payload)

		gate := make(chan struct{})
		var gateOnce sync.Once
		releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
		defer releaseGate()
		w := newQualGatedWriter(2, gate)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/commits/"+cm.ID+"/files/blob.bin", nil)
		done := make(chan struct{})
		go func() {
			q.h.ServeHTTP(w, req)
			close(done)
		}()
		qualWaitResult(t, "download backpressure", w.blocked)
		if w.Writes() != 2 {
			t.Fatalf("download writes before block = %d, want 2", w.Writes())
		}
		if maxWrite := w.MaxWrite(); maxWrite > downloadStreamBufferSize {
			t.Fatalf("download wrote %d-byte chunk, want <= %d", maxWrite, downloadStreamBufferSize)
		}
		select {
		case <-done:
			t.Fatal("download handler completed while downstream was blocked")
		default:
		}
		// Concurrent read succeeds while the first response is blocked.
		if got, err := q.c.GetFile(cm.ID, "blob.bin"); err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("concurrent read during blocked download len=%d err=%v", len(got), err)
		}

		releaseGate()
		qualWaitResult(t, "blocked download completion", done)
		if w.Status() != http.StatusOK {
			t.Fatalf("download status = %d, want 200", w.Status())
		}
		if got := w.BodyCopy(); !bytes.Equal(got, payload) {
			t.Fatalf("download body mismatch len=%d want=%d", len(got), len(payload))
		}
		t.Logf("observed download backpressure: max_write_chunk=%d writes=%d payload_bytes=%d handlers_blocked=1",
			w.MaxWrite(), w.Writes(), len(payload))
	})
}

// TestTransferQualificationFairness verifies that a stalled transfer does not
// starve concurrent uploads/downloads or monopolize the store lock, and that
// the stalled transfer resumes and commits without losing concurrent ops.
func TestTransferQualificationFairness(t *testing.T) {
	q := newQualTransferServer(t)
	cm := q.startCommit("fairness")
	seed := qualSmallFilePayload(71, 8<<10)
	q.upload(cm.ID, "seed.bin", seed)

	stalledPayload := qualSmallFilePayload(72, 192<<10)
	gate := make(chan struct{})
	var gateOnce sync.Once
	releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
	defer releaseGate()
	stalledBody := newQualGatedBodyReader(stalledPayload, 16<<10, gate, context.Background())
	req := httptest.NewRequest(http.MethodPut, "/api/v1/commits/"+cm.ID+"/files/stalled.bin", stalledBody)
	req.Body = stalledBody
	req.ContentLength = int64(len(stalledPayload))
	rec := httptest.NewRecorder()
	stalledDone := make(chan struct{})
	go func() {
		q.h.ServeHTTP(rec, req)
		close(stalledDone)
	}()
	qualWaitResult(t, "stalled upload first read", stalledBody.firstRead)
	qualWaitResult(t, "stalled upload block", stalledBody.blocked)

	const fastUploads = 12
	const fastDownloads = 4
	fastPayloads := make([][]byte, fastUploads)
	for i := range fastPayloads {
		fastPayloads[i] = qualSmallFilePayload(100+i, 1024+i*37)
	}
	errCh := make(chan error, fastUploads+fastDownloads)
	var wg sync.WaitGroup
	fastDone := make(chan struct{})
	fastStart := time.Now()
	go func() {
		defer close(fastDone)
		for i := range fastUploads {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				size := int64(len(fastPayloads[i]))
				p := fmt.Sprintf("fast-%02d.bin", i)
				if _, err := q.c.StreamUpload(cm.ID, p, bytes.NewReader(fastPayloads[i]), &client.StreamUploadOptions{Size: &size}); err != nil {
					errCh <- fmt.Errorf("fast upload %d: %w", i, err)
				}
			}(i)
		}
		for i := range fastDownloads {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				got, err := q.c.GetFile(cm.ID, "seed.bin")
				if err != nil {
					errCh <- fmt.Errorf("fast download %d: %w", i, err)
					return
				}
				if !bytes.Equal(got, seed) {
					errCh <- fmt.Errorf("fast download %d: content mismatch", i)
				}
			}(i)
		}
		wg.Wait()
	}()
	select {
	case <-fastDone:
	case <-time.After(5 * time.Second):
		t.Fatal("fast transfers starved while one upload was stalled")
	}
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	fastDur := time.Since(fastStart)
	select {
	case <-stalledDone:
		t.Fatal("stalled upload completed before its backpressure gate was released")
	default:
	}
	staging := qualStagingFiles(q.state)
	if len(staging) != 1 || staging[0].size != 16<<10 {
		t.Fatalf("staging during fairness stall = %+v, want stalled 16 KiB temp only", staging)
	}

	releaseGate()
	qualWaitResult(t, "stalled upload completion", stalledDone)
	if rec.Code != http.StatusOK {
		t.Fatalf("stalled upload status = %d body=%s", rec.Code, rec.Body.String())
	}
	stalledGot, err := q.c.GetFile(cm.ID, "stalled.bin")
	if err != nil || !bytes.Equal(stalledGot, stalledPayload) {
		t.Fatalf("stalled upload round-trip len=%d err=%v", len(stalledGot), err)
	}
	for i := range fastPayloads {
		got, err := q.c.GetFile(cm.ID, fmt.Sprintf("fast-%02d.bin", i))
		if err != nil || !bytes.Equal(got, fastPayloads[i]) {
			t.Fatalf("fast upload %d round-trip len=%d err=%v", i, len(got), err)
		}
	}
	if staging := qualStagingFiles(q.state); len(staging) != 0 {
		t.Fatalf("staging residue after fairness scenario: %+v", staging)
	}
	commitRec, err := q.d.store.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatalf("load commit after fairness scenario: %v", err)
	}
	if want := fastUploads + 2; len(commitRec.Ops) != want {
		t.Fatalf("commit ops after fairness scenario = %d, want %d (no lost concurrent ops)", len(commitRec.Ops), want)
	}
	t.Logf("observed fairness: stalled_upload_bytes=%d fast_uploads=%d fast_downloads=%d fast_elapsed=%s commit_ops=%d",
		len(stalledPayload), fastUploads, fastDownloads, fastDur.Round(time.Millisecond), len(commitRec.Ops))
}

type qualInterruptReader struct {
	data    []byte
	off     int
	first   int
	err     error
	callcnt int
}

func (r *qualInterruptReader) Read(p []byte) (int, error) {
	r.callcnt++
	if r.off < len(r.data) && r.off < r.first {
		limit := r.first
		if limit > len(r.data) {
			limit = len(r.data)
		}
		n := copy(p, r.data[r.off:limit])
		r.off += n
		return n, nil
	}
	return 0, r.err
}

// TestTransferQualificationCancellation cancels an in-flight streaming
// upload, a resumable chunk, and a download, checking cleanup/rollback and
// successful retry/resume.
func TestTransferQualificationCancellation(t *testing.T) {
	t.Run("upload-context-cancel-cleans-staging-and-retry-succeeds", func(t *testing.T) {
		q := newQualTransferServer(t)
		cm := q.startCommit("cancel-upload")
		payload := qualSmallFilePayload(81, 128<<10)
		pr, pw := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut,
			q.srv.URL+"/api/v1/commits/"+cm.ID+"/files/cancelled.bin", pr)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = int64(len(payload))
		req.Header.Set("Content-Type", "application/octet-stream")
		transport := &http.Transport{DisableCompression: true}
		hc := &http.Client{Transport: transport}
		doCh := make(chan error, 1)
		go func() {
			resp, err := hc.Do(req)
			if err == nil {
				resp.Body.Close()
				err = fmt.Errorf("unexpected upload success status %d", resp.StatusCode)
			}
			doCh <- err
		}()
		chunk := payload[:32<<10]
		writeCh := make(chan error, 1)
		go func() {
			_, err := pw.Write(chunk)
			writeCh <- err
		}()
		select {
		case err := <-writeCh:
			if err != nil {
				t.Fatalf("write initial upload chunk: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("initial upload chunk write did not reach the server")
		}
		qualWaitFor(t, 5*time.Second, "partial staged upload", func() bool {
			return qualStagingBytes(q.state) >= int64(len(chunk))
		})
		cancel()
		_ = pw.CloseWithError(context.Canceled)
		cancelErr := qualWaitResult(t, "canceled upload request", doCh)
		if cancelErr == nil {
			t.Fatal("canceled upload request reported success")
		}
		transport.CloseIdleConnections()
		qualWaitFor(t, 5*time.Second, "staging cleanup after cancellation", func() bool {
			return len(qualStagingFiles(q.state)) == 0
		})
		if _, err := q.c.GetFile(cm.ID, "cancelled.bin"); err == nil {
			t.Fatal("canceled upload committed a file")
		}
		commitRec, err := q.d.store.LoadCommitByID(cm.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(commitRec.Ops) != 0 {
			t.Fatalf("canceled upload appended %d commit op(s)", len(commitRec.Ops))
		}

		// Retry after cancellation succeeds with the exact content.
		q.upload(cm.ID, "cancelled.bin", payload)
		got, err := q.c.GetFile(cm.ID, "cancelled.bin")
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("retry after upload cancellation len=%d err=%v", len(got), err)
		}
		if staging := qualStagingFiles(q.state); len(staging) != 0 {
			t.Fatalf("staging residue after retry: %+v", staging)
		}
		t.Logf("observed upload cancellation: error=%q staging_residue=0 commit_ops_before_retry=0 retry_bytes=%d", cancelErr, len(got))
	})

	t.Run("resumable-chunk-cancel-rolls-back-and-resumes", func(t *testing.T) {
		q := newQualTransferServer(t)
		cm := q.startCommit("cancel-chunk")
		payload := qualSmallFilePayload(82, 32<<10)
		size := int64(len(payload))
		sha := qualTestDigest(payload)
		if _, err := q.c.StartUpload(cm.ID, "resume.bin", client.UploadSessionOptions{
			ID: "cancel-chunk-1", Size: &size, SHA256: sha,
		}); err != nil {
			t.Fatalf("start upload session: %v", err)
		}
		firstLen := len(payload) / 4
		if _, err := q.c.UploadChunk("cancel-chunk-1", 0, bytes.NewReader(payload[:firstLen]), int64(firstLen)); err != nil {
			t.Fatalf("first chunk: %v", err)
		}
		// The next chunk is interrupted mid-body by context cancellation.
		interrupted := &qualInterruptReader{
			data: payload[firstLen:], first: len(payload) / 4, err: context.Canceled,
		}
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/uploads/cancel-chunk-1", nil)
		req.Body = io.NopCloser(interrupted)
		req.ContentLength = -1
		req.Header.Set("Upload-Offset", fmt.Sprint(firstLen))
		rec := httptest.NewRecorder()
		q.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "read body") {
			t.Fatalf("interrupted chunk = %d %s, want 400 read body", rec.Code, rec.Body.String())
		}
		sess, err := q.c.UploadStatus("cancel-chunk-1")
		if err != nil {
			t.Fatalf("session status after interrupted chunk: %v", err)
		}
		if sess.Received != int64(firstLen) || len(sess.Chunks) != 1 {
			t.Fatalf("session after interrupted chunk = received %d chunks=%d, want %d/1", sess.Received, len(sess.Chunks), firstLen)
		}
		partPath := filepath.Join(q.state, ".tmp-uploads", "cancel-chunk-1.part")
		info, err := os.Stat(partPath)
		if err != nil {
			t.Fatalf("stat rolled back part: %v", err)
		}
		if info.Size() != int64(firstLen) {
			t.Fatalf("part size after rollback = %d, want %d", info.Size(), firstLen)
		}

		// Resume at the server-reported offset and complete exactly once.
		if _, err := q.c.UploadChunk("cancel-chunk-1", int64(firstLen), bytes.NewReader(payload[firstLen:]), int64(len(payload)-firstLen)); err != nil {
			t.Fatalf("resumed chunk: %v", err)
		}
		res, err := q.c.CompleteUpload("cancel-chunk-1")
		if err != nil {
			t.Fatalf("complete resumed upload: %v", err)
		}
		if res.Size != size || res.SHA256 != sha {
			t.Fatalf("completed upload identity = %+v, want %d/%s", res, size, sha)
		}
		got, err := q.c.GetFile(cm.ID, "resume.bin")
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("resumed content len=%d err=%v", len(got), err)
		}
		commitRec, err := q.d.store.LoadCommitByID(cm.ID)
		if err != nil || len(commitRec.Ops) != 1 {
			t.Fatalf("commit ops after resumed completion = %d err=%v, want 1", len(commitRec.Ops), err)
		}
		if err := q.c.AbortUpload("cancel-chunk-1"); err != nil {
			t.Fatalf("delete completed session metadata: %v", err)
		}
		t.Logf("observed chunk cancellation: rolled_back_offset=%d chunks=1 resumed_bytes=%d commit_ops=1",
			firstLen, len(payload)-firstLen)
	})

	t.Run("download-cancel-is-non-destructive", func(t *testing.T) {
		q := newQualTransferServer(t)
		cm := q.startCommit("cancel-download")
		payload := qualSmallFilePayload(83, 512<<10)
		q.upload(cm.ID, "big.bin", payload)
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			q.srv.URL+"/api/v1/commits/"+cm.ID+"/files/big.bin", nil)
		if err != nil {
			t.Fatal(err)
		}
		transport := &http.Transport{DisableCompression: true}
		hc := &http.Client{Transport: transport}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatalf("start download: %v", err)
		}
		head := make([]byte, 1024)
		if _, err := io.ReadFull(resp.Body, head); err != nil {
			resp.Body.Close()
			t.Fatalf("read download prefix: %v", err)
		}
		cancel()
		resp.Body.Close()
		transport.CloseIdleConnections()
		if !bytes.Equal(head, payload[:len(head)]) {
			t.Fatal("download prefix content mismatch before cancellation")
		}
		got, err := q.c.GetFile(cm.ID, "big.bin")
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("post-cancel download len=%d err=%v", len(got), err)
		}
		if staging := qualStagingFiles(q.state); len(staging) != 0 {
			t.Fatalf("download cancellation left staging residue: %+v", staging)
		}
		t.Logf("observed download cancellation: prefix_bytes=%d post_cancel_bytes=%d state_residue=0", len(head), len(got))
	})
}

// TestTransferQualificationCacheReclamation covers deterministic LRU cache
// reclamation during worker streaming materialization, CacheRef misses and
// full reshipping after eviction, stale temp cleanup on reopen, and a cache
// write fault that must not fail worker input materialization.
func TestTransferQualificationCacheReclamation(t *testing.T) {
	const payloadSize = 32 << 10
	payloads := [][]byte{
		qualSmallFilePayload(91, payloadSize),
		qualSmallFilePayload(92, payloadSize),
		qualSmallFilePayload(93, payloadSize),
		qualSmallFilePayload(94, payloadSize),
	}
	digests := make([]string, len(payloads))
	parts := make(map[string][]byte, len(payloads))
	for i, p := range payloads {
		digests[i] = qualTestDigest(p)
		parts[digests[i]] = p
	}
	fetcher := &qualStaticPartFetcher{parts: parts}
	cacheDir := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	cache, err := cachepkg.Open(cachepkg.Config{
		Dir: cacheDir, MaxBytes: 3 * payloadSize, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("open cache: %v", err)
	}
	materialize := func(i int, path string) {
		t.Helper()
		sf := execution.ShipFile{Path: path, Digest: digests[i], Size: int64(len(payloads[i])),
			Parts: []execution.ShipPart{{Digest: digests[i], Size: int64(len(payloads[i]))}}}
		dst := filepath.Join(t.TempDir(), path)
		missing, err := worker.MaterializeFile(dst, sf, worker.InputOptions{Cache: cache, Fetcher: fetcher, NodeName: "worker-cache"})
		if err != nil || missing {
			t.Fatalf("materialize payload %d: missing=%t err=%v", i, missing, err)
		}
		got, err := os.ReadFile(dst)
		if err != nil || !bytes.Equal(got, payloads[i]) {
			t.Fatalf("materialized payload %d mismatch len=%d err=%v", i, len(got), err)
		}
	}
	for i := range 3 {
		now = now.Add(time.Second)
		materialize(i, fmt.Sprintf("in-%d.bin", i))
	}
	// Touch payload 0 via a CacheRef so payload 1 becomes least-recently used.
	now = now.Add(time.Second)
	touchDst := filepath.Join(t.TempDir(), "touch.bin")
	missing, err := worker.MaterializeFile(touchDst, execution.ShipFile{
		Path: "touch.bin", Digest: digests[0], Size: int64(len(payloads[0])), CacheRef: true,
	}, worker.InputOptions{Cache: cache, NodeName: "worker-cache"})
	if err != nil || missing {
		t.Fatalf("cache touch: missing=%t err=%v", missing, err)
	}
	// Materializing payload 3 exceeds MaxBytes and deterministically evicts LRU payload 1.
	now = now.Add(time.Second)
	materialize(3, "in-3.bin")
	if cache.Contains(digests[1]) {
		t.Fatalf("LRU payload was not evicted; cache digests=%v", cache.Digests())
	}
	if !cache.Contains(digests[0]) || !cache.Contains(digests[2]) || !cache.Contains(digests[3]) {
		t.Fatalf("unexpected retained cache entries=%v", cache.Digests())
	}
	stats := cache.Stats()
	if stats.Bytes > 3*payloadSize || stats.Evictions == 0 || stats.EvictedBytes == 0 {
		t.Fatalf("cache stats after reclamation = %+v", stats)
	}
	if leftovers := qualCacheTempFiles(cacheDir); len(leftovers) != 0 {
		t.Fatalf("cache temp residue after reclamation: %v", leftovers)
	}
	entries, err := os.ReadDir(filepath.Join(cacheDir, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != stats.Entries {
		t.Fatalf("cache object files = %d, stats entries = %d", len(entries), stats.Entries)
	}

	// A CacheRef for the evicted digest is a miss with no destination, then
	// full content reshipping materializes it and caches it again.
	missDir := t.TempDir()
	missDst := filepath.Join(missDir, "miss.bin")
	missing, err = worker.MaterializeFile(missDst, execution.ShipFile{
		Path: "miss.bin", Digest: digests[1], Size: int64(len(payloads[1])), CacheRef: true,
	}, worker.InputOptions{Cache: cache, NodeName: "worker-cache"})
	if err != nil || !missing {
		t.Fatalf("evicted CacheRef = missing=%t err=%v, want missing", missing, err)
	}
	if _, err := os.Stat(missDst); !os.IsNotExist(err) {
		t.Fatalf("cache miss left destination: %v", err)
	}
	if entries, _ := os.ReadDir(missDir); len(entries) != 0 {
		t.Fatalf("cache miss left temp files: %v", entries)
	}
	now = now.Add(time.Second)
	materialize(1, "reshipped.bin")
	if !cache.Contains(digests[1]) {
		t.Fatal("reshipped payload was not cached again")
	}

	// A stale .tmp-* from an interrupted cache write is reclaimed on reopen.
	staleTmp := filepath.Join(cacheDir, "objects", ".tmp-crashed")
	if err := os.WriteFile(staleTmp, []byte("partial-cache-write"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(staleTmp, old, old); err != nil {
		t.Fatal(err)
	}
	reopened, err := cachepkg.Open(cachepkg.Config{
		Dir: cacheDir, MaxBytes: 3 * payloadSize, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("reopen cache: %v", err)
	}
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("stale cache temp survived reopen: %v", err)
	}

	// A cache directory write fault is non-fatal: the verified input is
	// still materialized for the worker and scratch residue is removed.
	h := newFSFaultHarness(t)
	restore := h.UnavailableDir(filepath.Join(cacheDir, "objects"))
	faultPayload := qualSmallFilePayload(95, 8<<10)
	faultDigest := qualTestDigest(faultPayload)
	faultFetcher := &qualStaticPartFetcher{parts: map[string][]byte{faultDigest: faultPayload}}
	faultDstDir := t.TempDir()
	faultDst := filepath.Join(faultDstDir, "fault.bin")
	faultShip := execution.ShipFile{Path: "fault.bin", Digest: faultDigest, Size: int64(len(faultPayload)),
		Parts: []execution.ShipPart{{Digest: faultDigest, Size: int64(len(faultPayload))}}}
	missing, err = worker.MaterializeFile(faultDst, faultShip, worker.InputOptions{
		Cache: reopened, Fetcher: faultFetcher, NodeName: "worker-cache",
	})
	if err != nil || missing {
		t.Fatalf("materialize with cache write fault: missing=%t err=%v", missing, err)
	}
	got, err := os.ReadFile(faultDst)
	if err != nil || !bytes.Equal(got, faultPayload) {
		t.Fatalf("materialized content during cache fault len=%d err=%v", len(got), err)
	}
	if entries, _ := os.ReadDir(faultDstDir); len(entries) != 1 || entries[0].Name() != "fault.bin" {
		t.Fatalf("cache write fault left destination residue: %v", entries)
	}
	if err := restore.Release(); err != nil {
		t.Fatalf("release cache fault: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "objects", digests[0])); err != nil {
		t.Fatalf("cache entries lost across injected write fault: %v", err)
	}
	t.Logf("observed cache reclamation: max_bytes=%d entries=%d bytes=%d evictions=%d evicted_bytes=%d reshipped=true stale_temps_reclaimed=1 cache_fault_nonfatal=true",
		3*payloadSize, stats.Entries, stats.Bytes, stats.Evictions, stats.EvictedBytes)
}

// TestTransferQualificationDiskPressureRecovery drives the disk-pressure
// state machine over real transfer state: warning reclaim removes old job
// scratch and unreferenced CAS blobs while preserving protected commits,
// job records, and active upload staging; critical pressure pauses admission;
// a reclaim fault is recorded without deleting protected state; recovery
// resumes admission and a subsequent streaming store write succeeds.
func TestTransferQualificationDiskPressureRecovery(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	now := time.Now().UTC()

	// Protected transfer state: committed file, terminal job record, and an
	// in-flight upload staging file that reclaim must never touch.
	commitTestFiles(t, d.store, "protect", "master", map[string]string{"data.txt": "protected-transfer"})
	oldFinished := now.Add(-48 * time.Hour).Format(time.RFC3339Nano)
	rec := &jobRec{ID: "transfer-job", Pipeline: "protect", State: stateSuccess, Started: oldFinished, Finished: oldFinished}
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	scratchDir := filepath.Join(state, "jobs", "transfer-job", "in")
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scratchFile := filepath.Join(scratchDir, "old-scratch")
	if err := os.WriteFile(scratchFile, bytes.Repeat([]byte("s"), 16<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(scratchFile, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	activeStageDir := d.store.StagingDir()
	if err := os.MkdirAll(activeStageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	activeStage := filepath.Join(activeStageDir, "active-upload.part")
	activeStageData := []byte("in-flight-upload-bytes")
	if err := os.WriteFile(activeStage, activeStageData, 0o644); err != nil {
		t.Fatal(err)
	}
	staleBlobData := []byte("unreferenced-old-transfer-blob")
	staleBlobSHA := qualTestDigest(staleBlobData)
	staleBlobPath := d.store.ObjectPath(staleBlobSHA)
	if err := os.MkdirAll(filepath.Dir(staleBlobPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleBlobPath, staleBlobData, 0o644); err != nil {
		t.Fatal(err)
	}
	d.jobRetention = time.Hour
	d.jobViewRetention = time.Hour

	if _, err := d.setDiskPressureConfig(client.DiskPressureConfig{
		SchemaVersion: 1, Enabled: true,
		WarningPercent: 85, CriticalPercent: 92, ResumePercent: 80,
		ReclaimMode: "auto", ReclaimInterval: "1m",
	}); err != nil {
		t.Fatal(err)
	}

	// Warning threshold: safe reclaim runs and frees scratch + stale CAS.
	setSyntheticDiskPressureStorage(t, d, 1000, 140, true) // 86%
	st, err := d.evaluateDiskPressure(now, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != client.DiskPressureStateWarning || st.ReclaimCount != 1 ||
		st.LastReclaim == nil || st.LastReclaim.ReclaimedBytes <= 0 || st.LastReclaim.TotalRemoved <= 0 {
		t.Fatalf("warning reclaim status = %+v", st)
	}
	if _, err := os.Stat(scratchFile); !os.IsNotExist(err) {
		t.Fatalf("old transfer job scratch was not reclaimed: %v", err)
	}
	if _, err := os.Stat(staleBlobPath); !os.IsNotExist(err) {
		t.Fatalf("unreferenced CAS blob was not reclaimed: %v", err)
	}
	if _, err := os.Stat(activeStage); err != nil {
		t.Fatalf("active upload staging was reclaimed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "jobs", "transfer-job", "job.json")); err != nil {
		t.Fatalf("protected job record lost during reclaim: %v", err)
	}
	head := d.store.HeadCommit("protect", "master")
	if head == "" {
		t.Fatal("protected repo head missing after reclaim")
	}
	if got, err := d.store.GetFile(head, "data.txt"); err != nil || string(got) != "protected-transfer" {
		t.Fatalf("protected transfer file after reclaim = %q err=%v", got, err)
	}
	warningRemoved := st.LastReclaim.TotalRemoved
	warningBytes := st.LastReclaim.ReclaimedBytes

	// Critical pressure pauses admission; a reclaim fault is recorded and
	// preserves protected/active state.
	setSyntheticDiskPressureStorage(t, d, 1000, 70, true) // 93%
	st, err = d.evaluateDiskPressure(now.Add(time.Second), false, false)
	if err != nil || st.State != client.DiskPressureStateCritical || !st.PausedAdmissions {
		t.Fatalf("critical status = %+v err=%v", st, err)
	}
	d.runtime().diskPressureReclaimFn = func(time.Time) (client.RetentionApplyResult, error) {
		return client.RetentionApplyResult{}, errors.New("injected transfer reclaim failure")
	}
	st, err = d.evaluateDiskPressure(now.Add(2*time.Minute), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.ReclaimFailures != 1 || st.LastReclaim == nil ||
		!strings.Contains(st.LastReclaim.Error, "injected transfer reclaim failure") ||
		st.State != client.DiskPressureStateCritical || !st.PausedAdmissions {
		t.Fatalf("reclaim fault status = %+v", st)
	}
	if _, err := os.Stat(activeStage); err != nil {
		t.Fatalf("active staging lost during reclaim fault: %v", err)
	}
	if got, err := d.store.GetFile(head, "data.txt"); err != nil || string(got) != "protected-transfer" {
		t.Fatalf("protected transfer file after reclaim fault = %q err=%v", got, err)
	}
	// Admission is refused with structured disk-pressure evidence.
	createDeadlineTestPipeline(t, d, "disk-transfer-pause", "", "")
	job := waitTerminalJob(t, d, "disk-transfer-pause")
	if job.State != stateFailure || !strings.Contains(job.Reason, "disk_pressure_paused") ||
		job.DiskPressure == nil || !job.DiskPressure.Paused {
		t.Fatalf("paused admission job = %+v", job)
	}

	// Clear the fault and storage pressure: admission recovers and a fresh
	// streaming store transfer succeeds.
	d.runtime().diskPressureReclaimFn = nil
	setSyntheticDiskPressureStorage(t, d, 1000, 250, true) // 75%
	st, err = d.evaluateDiskPressure(now.Add(3*time.Minute), true, false)
	if err != nil || st.State != client.DiskPressureStateNormal || st.PausedAdmissions || st.Alerts[0].Status != "healthy" {
		t.Fatalf("recovery status = %+v err=%v", st, err)
	}
	probe := &jobRec{ID: "transfer-recovery-probe", Pipeline: "disk-transfer-pause"}
	if err := (daemonJobDiskPressure{d: d}).Check(pipelineRec{Pipeline: client.Pipeline{Name: "disk-transfer-pause"}}, probe); err != nil {
		t.Fatalf("admission did not resume after disk-pressure recovery: %v", err)
	}
	postPayload := qualSmallFilePayload(96, 16<<10)
	cm, err := d.store.StartCommit("protect", "master", "")
	if err != nil {
		t.Fatalf("start post-recovery commit: %v", err)
	}
	blob, err := d.store.StageBlob(bytes.NewReader(postPayload), 0)
	if err != nil {
		t.Fatalf("stage post-recovery transfer: %v", err)
	}
	if err := d.store.CommitStagedPath(cm.ID, "after-recovery.bin", blob, false); err != nil {
		t.Fatalf("commit post-recovery transfer: %v", err)
	}
	got, err := d.store.GetFile(cm.ID, "after-recovery.bin")
	if err != nil || !bytes.Equal(got, postPayload) {
		t.Fatalf("post-recovery transfer content len=%d err=%v", len(got), err)
	}
	if _, err := os.Stat(activeStage); err != nil {
		t.Fatalf("active staging lost across recovery: %v", err)
	}
	t.Logf("observed disk-pressure recovery: warning_removed=%d warning_bytes=%d streaming_failures=%d recovery_state=%s post_recovery_transfer_bytes=%d",
		warningRemoved, warningBytes, st.ReclaimFailures, st.State, len(got))
}
