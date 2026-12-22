package main

// The execution-host worker. One binary, busybox-style: the
// same sandman that runs the control plane also runs `sandman worker`, a
// host-side execution participant. A worker joins the cluster using
// configuration set at host setup time — the control plane's address and
// the join token — and registers itself with its placement labels and its
// own exec endpoint; the pipeline definition never names the host. The
// control plane pushes datum executions to the endpoint; the worker
// materializes the datum, runs the container, and returns the output
// files for the control plane to store into the output commit.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"sandman/client"
	cachepkg "sandman/internal/cache"
	"sandman/internal/store"
)

// execRequest is the wire contract between the control plane and a worker
// for one datum attempt: the datum's per-side input files, the transform's
// command(s), and the execution parameters. Resources follow the
// same mapping as a local run: memory limit → --memory, memory request →
// --memory-reservation, CPU (limit, or request when no limit) → --cpus.
type execRequest struct {
	JobID             string       `json:"jobID"`
	Index             int          `json:"index"`
	Attempt           int          `json:"attempt"`
	Cname             string       `json:"cname"`
	Image             string       `json:"image,omitempty"`
	Cmd               []string     `json:"cmd,omitempty"`
	Stdin             []string     `json:"stdin,omitempty"`
	ErrCmd            []string     `json:"errCmd,omitempty"`
	ErrStdin          []string     `json:"errStdin,omitempty"`
	Env               []string     `json:"env"`
	Sides             []execSide   `json:"sides"`
	Volumes           []execVolume `json:"volumes,omitempty"`
	Memory            string       `json:"memory,omitempty"`
	MemoryReservation string       `json:"memoryReservation,omitempty"`
	CPU               float64      `json:"cpu,omitempty"`
	DatumTimeout      string       `json:"datumTimeout,omitempty"`
	DeadlineAt        string       `json:"deadlineAt,omitempty"`
	AcceptReturnCode  int          `json:"acceptReturnCode,omitempty"`
	User              string       `json:"user,omitempty"`
	Workdir           string       `json:"workdir,omitempty"`
	// Gpus are the device indices (docker/CUDA numbering) this attempt is
	// allocated by the control plane; empty means no GPU. The container
	// sees exactly these devices — never "all GPUs".
	Gpus []int `json:"gpus,omitempty"`
	// Stream asks the worker to answer as NDJSON events (live output, then
	// the result) instead of one JSON result. Optional and additive: a
	// worker predating it ignores the field and replies with the ordinary
	// JSON result, which the client accepts. The control plane never sets
	// it; only `sandman run --worker` does.
	Stream bool `json:"stream,omitempty"`
}

// execStreamType is the content type of a streamed exec reply: one JSON
// event per line (see execStreamEvent). A client detects this type to
// choose live decoding over the single-result JSON reply.
const execStreamType = "application/x-ndjson"

// execStreamEvent is one line of a streamed exec reply: "out" carries a
// chunk of the run's combined output (bytes are base64 in JSON, so
// non-text output survives), and the final "result" carries the same
// execResult the non-streaming endpoint returns.
type execStreamEvent struct {
	Type   string      `json:"type"`
	Data   []byte      `json:"data,omitempty"`
	Result *execResult `json:"result,omitempty"`
}

// execVolume is one pipeline-customization volume, mounted at
// /sandman/volumes/<name>: a host path the operator provides, or a fresh
// per-attempt directory (emptyDir) — the same vocabulary the control plane's
// local executor applies.
type execVolume struct {
	Name     string `json:"name"`
	HostPath string `json:"hostPath,omitempty"`
	EmptyDir bool   `json:"emptyDir,omitempty"`
}

// execSide is one input side's files for the attempt, shipped as content.
type execSide struct {
	Name  string     `json:"name"`
	Files []shipFile `json:"files,omitempty"`
}

// shipFile is one file's content crossing the wire. Data is the legacy
// inline payload (JSON []byte carries base64, sent only to workers that did
// not advertise streaming input support); Parts is the streaming form: an
// ordered list of stored content-addressed blobs the capable worker streams
// from the control plane's object endpoint. Digest is the full file's
// lowercase hex SHA-256 and Size its exact byte count when known. CacheRef
// marks a digest-only reference that a cache-enabled worker resolves locally
// and verifies. Older workers ignore Digest/CacheRef/Size/Parts and receive
// Data; CacheRef/Parts are sent only to workers that advertised the matching
// capability.
type shipFile struct {
	Path     string     `json:"path"`
	Data     []byte     `json:"data,omitempty"`
	Digest   string     `json:"digest,omitempty"`
	CacheRef bool       `json:"cacheRef,omitempty"`
	Size     int64      `json:"size,omitempty"`
	Parts    []shipPart `json:"parts,omitempty"`
}

// execResult is the worker's reply: the primary and error-handler exit
// codes, the output tail, whether the datum timeout killed the run, and
// the produced output files. Error carries a scan/host failure when the
// attempt could not be produced at all.
type execResult struct {
	PrimaryCode        int        `json:"primaryCode"`
	ErrCode            int        `json:"errCode,omitempty"`
	Tail               string     `json:"tail,omitempty"`
	TimedOut           bool       `json:"timedOut,omitempty"`
	JobDeadlineExpired bool       `json:"jobDeadlineExpired,omitempty"`
	Outputs            []shipFile `json:"outputs,omitempty"`
	Error              string     `json:"error,omitempty"`
	// Log is the attempt's combined output, so the control plane can write
	// the job's log for work that ran here: a placed datum's output exists
	// only in this process, and without it `sandman logs` was empty for
	// exactly the jobs an operator most needs to read.
	Log string `json:"log,omitempty"`
	// ImageDigest is the immutable digest the worker resolved for the
	// image it ran, so the control plane's job record names what actually
	// executed. Empty means the worker could not observe it (image absent,
	// no repo digest, old worker) — explicit unknown, not a fabricated
	// value.
	ImageDigest string `json:"imageDigest,omitempty"`
	// MissingInputs lists digest references the worker could not satisfy
	// from its input cache (missing, expired, or corrupted). The control
	// plane re-ships the bytes and retries; no container was started.
	MissingInputs []string `json:"missingInputs,omitempty"`
	// CPUSeconds is measured user+system CPU time when the execution
	// backend reported it; omitted/nil is explicit unknown.
	CPUSeconds *float64 `json:"cpuSeconds,omitempty"`
}

// maxShippedLog bounds the output returned with a result: a runaway
// transform must not turn the response into an unbounded payload. It is far
// above what a datum normally prints, and when it bites the log says so.
// (The local path streams to the log file with no cap; this one travels in
// the result.)
const maxShippedLog = 16 << 20

func shippedLog(s string) string {
	if len(s) <= maxShippedLog {
		return s
	}
	return s[:maxShippedLog] + "\n[output truncated at 16 MiB by the execution host]\n"
}

// cmdWorker runs the host-side execution participant: register with the
// control plane, heartbeat, and serve the exec endpoint.
func cmdWorker(args []string) {
	fs := flag.NewFlagSet("worker", flag.ExitOnError)
	name := fs.String("name", "", "host name (default: this host's hostname)")
	control := fs.String("control", "", "control plane URL, e.g. http://127.0.0.1:4242 (default: discover the daemon via mDNS)")
	authUser := fs.String("auth-user", "", "control-plane HTTP Basic Auth user (default $SANDMAN_AUTH_USER)")
	authPassword := fs.String("auth-password", "", "control-plane HTTP Basic Auth password (default $SANDMAN_AUTH_PASSWORD; prefer env or -auth-password-file)")
	authPasswordFile := fs.String("auth-password-file", "", "read the control-plane HTTP Basic Auth password from a file (default $SANDMAN_AUTH_PASSWORD_FILE)")
	port := fs.Int("port", 0, "exec endpoint port (0 = ephemeral)")
	advertise := fs.String("advertise", "", "host:port the control plane must dial to reach this worker (required for placement on a remote host; binds the exec endpoint on all interfaces — set SANDMAN_WORKER_TOKEN on both ends when the control plane is on another host)")
	shutdownGrace := fs.Duration("shutdown-grace", 30*time.Second, "grace period to wait for in-flight work during graceful shutdown before killing containers")
	var labels multiFlag
	fs.Var(&labels, "label", "placement label this host bears (repeatable)")
	var gpuFilter multiFlag
	fs.Var(&gpuFilter, "gpu", "GPU device index this worker makes schedulable (repeatable; default: every GPU detected)")
	cacheDir, cacheMaxBytes, cacheMaxAge, cacheFlagErr := workerCacheFlags(fs)
	if cacheFlagErr != nil {
		fmt.Fprintf(os.Stderr, "sandman worker: cache config: %v\n", cacheFlagErr)
		os.Exit(2)
	}
	if handleLegacyHelp(fs, args) {
		return
	}
	fs.Parse(args)
	if *shutdownGrace <= 0 {
		fmt.Fprintln(os.Stderr, "sandman worker: shutdown-grace must be positive")
		os.Exit(2)
	}
	controlAuth, err := authFromEnv(*authUser, *authPassword, *authPasswordFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandman worker: auth: %v\n", err)
		os.Exit(2)
	}
	// The shared worker token is read once. Empty means the exec endpoint
	// and the control plane's host registry stay open (trusted-LAN
	// default); set on both ends it makes registration and direct exec
	// fail closed.
	workerToken := workerTokenFromEnv()
	workerCache, err := openWorkerCache(*cacheDir, *cacheMaxBytes, *cacheMaxAge)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandman worker: cache: %v\n", err)
		os.Exit(1)
	}
	if *name == "" {
		// a bare `sandman worker` is a legal default worker: the unit and
		// installer can omit every flag, and the node still joins the
		// fleet under its hostname with the daemon discovered via mDNS
		// (placement needs -advertise, which stays explicit — the exec
		// endpoint is open unless SANDMAN_WORKER_TOKEN is set).
		host, err := os.Hostname()
		if err != nil || host == "" {
			fmt.Fprintln(os.Stderr, "sandman worker: -name is required (cannot determine hostname)")
			os.Exit(2)
		}
		*name = host
	}
	if workerCache != nil {
		fmt.Fprintf(os.Stderr, "sandman worker %s: input cache enabled (max %d bytes)\n", *name, workerCache.Stats().MaxBytes)
	}

	// A worker with no explicit control plane discovers the daemon on the
	// LAN: the daemon advertises _sandman._tcp with role=daemon, so the
	// worker browses and takes the first daemon's address (the fleet
	// expects exactly one). Retry until found — the register loop below
	// also retries forever, and a worker without a control plane is
	// useless anyway; the log says what it is doing.
	if *control == "" {
		fmt.Fprintf(os.Stderr, "sandman worker %s: -control unset — discovering the daemon via mDNS\n", *name)
		for *control == "" {
			if c := discoverDaemon(3 * time.Second); c != "" {
				*control = c
				break
			}
			fmt.Fprintf(os.Stderr, "sandman worker %s: no daemon found on the LAN yet — retrying\n", *name)
			time.Sleep(5 * time.Second)
		}
		fmt.Fprintf(os.Stderr, "sandman worker %s: discovered control plane %s\n", *name, *control)
	}

	if *advertise != "" {
		if *port == 0 {
			fmt.Fprintln(os.Stderr, "sandman worker: -advertise requires an explicit -port")
			os.Exit(2)
		}
		if _, _, err := net.SplitHostPort(*advertise); err != nil {
			fmt.Fprintf(os.Stderr, "sandman worker: -advertise must be host:port: %v\n", err)
			os.Exit(2)
		}
	}

	// the exec listener binds loopback by default: without a worker token
	// the endpoint is open, so it must not be reachable off-host unless the
	// operator explicitly advertises a reachable address (remote
	// placement) — then it listens on every interface so the
	// advertised host is actually reachable, and registers the
	// advertised address instead of the literal listener address (the
	// control plane dials h.Addr for both exec and the service's
	// internal port, so a loopback registration would make the control
	// plane dial ITS OWN loopback on a true remote host).
	bind := fmt.Sprintf("127.0.0.1:%d", *port)
	if *advertise != "" {
		bind = fmt.Sprintf("0.0.0.0:%d", *port)
	}
	ln, err := net.Listen("tcp", bind)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandman worker: listen: %v\n", err)
		os.Exit(1)
	}
	addr := ln.Addr().String()
	if *advertise != "" {
		addr = *advertise
	}
	mux := http.NewServeMux()
	dl := newInputDownloader(*control, controlAuth, workerToken)
	drainTracker := newWorkerShutdownTracker()
	mux.HandleFunc("POST /exec", workerExecHandlerWithDownloaderAndTracker(*name, workerToken, workerCache, dl, drainTracker))
	// remote service support: the control plane asks the worker
	// to keep a service container alive serving a materialized input
	// directory; the control-plane host proxies its external port to
	// host:internal, so clients never need this worker's address.
	mux.HandleFunc("POST /service", func(w http.ResponseWriter, r *http.Request) {
		if !drainTracker.canAccept() {
			drainTracker.writeDraining(w)
			return
		}
		var req serviceStartRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		digest, err := runRemoteServiceWithDownloader(req, dl, r.Context())
		if err != nil {
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]string{"ok": "true", "imageDigest": digest})
	})
	mux.HandleFunc("POST /service/refresh", func(w http.ResponseWriter, r *http.Request) {
		var req serviceRefreshRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := refreshRemoteServiceWithDownloader(req, dl, r.Context()); err != nil {
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]string{"ok": "true"})
	})
	mux.HandleFunc("DELETE /service", func(w http.ResponseWriter, r *http.Request) {
		var req serviceStopRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		stopRemoteService(req.Name)
		writeJSON(w, map[string]string{"ok": "true"})
	})
	// The exec port multiplexes HTTP and the fabric text protocol, like the
	// daemon's port: /exec and /service are HTTP; HELLO/STATS answer the
	// fleet's nodes/stats/dashboard views, so a worker is a first-class
	// fleet citizen (a loopback-bound worker advertises nothing and stays
	// invisible until -advertise makes it reachable).
	apiConns := make(chan net.Conn)
	apiSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	go apiSrv.Serve(&chanListener{ch: apiConns, done: make(chan struct{})})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				fmt.Fprintf(os.Stderr, "sandman worker %s: accept: %v\n", *name, err)
				time.Sleep(100 * time.Millisecond)
				continue
			}
			go guard(func() {
				routeConn(c, apiConns, textBackend{
					nodeName: *name,
					handleNodes: func(w *bufio.Writer) {
						// a worker has no peer registry; an empty reply
						// ends the daemon's registry-gossip dial cleanly
						_ = writeLine(w, "NODES", "0")
					},
					handleStats: func(w *bufio.Writer) {
						// no background cpu ticker on the worker: sample
						// a short window on demand so the dashboard's
						// host-cpu column has a real number
						prev := readCpu()
						time.Sleep(300 * time.Millisecond)
						writeStatsReply(w, cpuBusyDelta(prev, readCpu()))
					},
				}.serve)
			})
		}
	}()

	// Advertise in mDNS only when the worker is reachable off-host
	// (-advertise set): the fleet discovers execution hosts the same way it
	// discovers control planes, and the advertised addr is what consumers
	// dial (never a loopback/bridge browse address). A loopback worker has
	// nothing to advertise.
	if *advertise != "" {
		srv, err := advertiseMDNS(*name, *port, "worker", *advertise)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sandman worker %s: mDNS advertise failed: %v\n", *name, err)
		} else {
			defer srv.Shutdown()
		}
	}
	fmt.Fprintf(os.Stderr, "sandman worker %s: exec endpoint %s, labels %v\n", *name, addr, labels)

	// On SIGTERM/SIGINT: stop accepting new exec/service work, wait for
	// in-flight requests up to -shutdown-grace, kill any straggler
	// containers, stop tracked service containers, drain the API, close the
	// listener, deregister from the control plane (releasing placement
	// leases), and return so the mDNS goodbye defer runs. A crash skips
	// this path; daemon recovery reconciles stale work at next start.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		drainTracker.beginDrain()
		active, _ := drainTracker.snapshot()
		fmt.Fprintf(os.Stderr, "sandman worker %s: graceful shutdown: draining %d in-flight exec request(s) (grace %s)\n", *name, active, *shutdownGrace)
		graceCtx, graceCancel := context.WithTimeout(context.Background(), *shutdownGrace)
		drained := drainTracker.wait(graceCtx)
		graceCancel()
		if !drained {
			killed := drainTracker.killActive()
			fmt.Fprintf(os.Stderr, "sandman worker %s: shutdown grace elapsed: killed %d active container(s)\n", *name, killed)
			settleCtx, settleCancel := context.WithTimeout(context.Background(), 5*time.Second)
			drainTracker.wait(settleCtx)
			settleCancel()
		}
		workerServicesMu.Lock()
		names := make([]string, 0, len(workerServices))
		for serviceName := range workerServices {
			names = append(names, serviceName)
		}
		workerServicesMu.Unlock()
		for _, serviceName := range names {
			stopRemoteService(serviceName)
		}
		drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := apiSrv.Shutdown(drainCtx); err != nil {
			fmt.Fprintf(os.Stderr, "sandman worker %s: api drain: %v\n", *name, err)
		}
		ln.Close()
		if err := deregisterHost(*control, *name, controlAuth, workerToken); err != nil {
			fmt.Fprintf(os.Stderr, "sandman worker %s: deregister: %v\n", *name, err)
		} else {
			fmt.Fprintf(os.Stderr, "sandman worker %s: deregistered from control plane\n", *name)
		}
	}()

	gpus := detectGPUs(gpuFilter)
	if len(gpus) > 0 {
		names := make([]string, 0, len(gpus))
		for _, g := range gpus {
			names = append(names, fmt.Sprintf("%d:%s", g.Index, g.Name))
		}
		fmt.Fprintf(os.Stderr, "sandman worker %s: GPUs schedulable: %v\n", *name, names)
	}
	var lastCacheReportErr time.Time
	for {
		if err := registerHost(*control, *name, addr, labels, gpus, controlAuth, workerToken); err != nil {
			fmt.Fprintf(os.Stderr, "sandman worker %s: register: %v\n", *name, err)
		} else if err := reportHostCache(*control, *name, cacheReportFrom(workerCache), controlAuth, workerToken); err != nil {
			// An older control plane has no cache-report route; keep the
			// worker heartbeat unaffected and log at most every 5 minutes.
			if time.Since(lastCacheReportErr) > 5*time.Minute {
				fmt.Fprintf(os.Stderr, "sandman worker %s: cache report: %v\n", *name, err)
				lastCacheReportErr = time.Now()
			}
		}
		select {
		case <-ctx.Done():
			<-shutdownDone
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// workerExecHandler serves the worker's direct POST /exec. When token is
// non-empty the request must carry it before the body is decoded or any
// container starts; rejection is a uniform 401 and never echoes the token.
// An empty token is the historical default-off endpoint.
func workerExecHandler(nodeName, token string) http.HandlerFunc {
	return workerExecHandlerImpl(nodeName, token, nil)
}

// workerExecHandlerImpl is workerExecHandler with an optional input cache.
func workerExecHandlerImpl(nodeName, token string, c *cachepkg.Cache) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !workerTokenOK(r, token) {
			rejectWorkerToken(w)
			return
		}
		var req execRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if req.Stream {
			serveExecStreamImpl(w, r, nodeName, req, c)
			return
		}
		writeJSON(w, runExecToWithCache(nodeName, req, nil, c))
	}
}

// detectGPUs enumerates the worker's NVIDIA GPUs via nvidia-smi and
// returns the devices the operator made schedulable (every detected
// device when the filter is empty). A host without the NVIDIA driver or
// toolkit advertises no GPUs, and GPU pipelines are simply never placed
// there. Enumerated once at startup: device topology is static for the
// process's lifetime.
func detectGPUs(filter []string) []GpuInfo {
	out, err := exec.Command("nvidia-smi",
		"--query-gpu=index,name,memory.total", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	filtered := map[int]bool{}
	for _, f := range filter {
		if i, err := strconv.Atoi(f); err == nil {
			filtered[i] = true
		}
	}
	var gpus []GpuInfo
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		// "0, NVIDIA GeForce RTX 3090, 24576"
		parts := strings.SplitN(line, ",", 3)
		if len(parts) != 3 {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		if len(filtered) > 0 && !filtered[idx] {
			continue
		}
		mem, _ := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
		gpus = append(gpus, GpuInfo{Index: idx, Name: strings.TrimSpace(parts[1]), MemoryMiB: mem})
	}
	return gpus
}

// registerHost joins (or refreshes) the worker in the control plane's
// host registry. The shared worker token, when set, travels in
// X-Sandman-Worker-Token alongside any HTTP Basic Auth credentials.
func registerHost(control, name, addr string, labels []string, gpus []GpuInfo, auth authConfig, workerToken string) error {
	body, err := json.Marshal(map[string]any{
		"name": name, "addr": addr, "labels": labels, "gpus": gpus, "streamInputs": true,
		"version": Version, "protocol": CurrentWorkerProtocol, "capabilities": workerCapabilities(),
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", strings.TrimRight(control, "/")+"/api/v1/hosts", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	auth.apply(req)
	applyWorkerToken(req, workerToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// serveExecStream answers a streamed ad-hoc exec: NDJSON "out" events as
// the container writes, then one "result" event. The ordinary JSON path
// is untouched, so a control plane (which never sets Stream) and older
// clients see exactly the old reply. A client that goes away kills the
// container it named — streaming is interactive, and an abandoned
// `sandman run --worker` must not leave the transform running.
func serveExecStreamImpl(w http.ResponseWriter, r *http.Request, nodeName string, req execRequest, c *cachepkg.Cache) {
	serveExecStreamWithDownloader(w, r, nodeName, req, c, nil)
}

// serveExecStreamWithDownloader is serveExecStreamImpl with streaming input
// downloads from the control plane.
func serveExecStreamWithDownloader(w http.ResponseWriter, r *http.Request, nodeName string, req execRequest, c *cachepkg.Cache, dl *inputDownloader) {
	w.Header().Set("Content-Type", execStreamType)
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	var mu sync.Mutex
	enc := json.NewEncoder(w)
	write := func(ev execStreamEvent) error {
		mu.Lock()
		defer mu.Unlock()
		if err := enc.Encode(ev); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}
	done := make(chan struct{})
	defer close(done)
	if req.Cname != "" {
		go func() {
			select {
			case <-r.Context().Done():
				exec.Command("docker", "kill", req.Cname).Run()
			case <-done:
			}
		}()
	}
	live := writerFunc(func(p []byte) (int, error) {
		if err := write(execStreamEvent{Type: "out", Data: p}); err != nil {
			return 0, err
		}
		return len(p), nil
	})
	res := runExecToWithDownload(nodeName, req, live, c, dl, r.Context())
	_ = write(execStreamEvent{Type: "result", Result: &res})
}

// writerFunc adapts a function to io.Writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// runExec executes one datum attempt on the worker.
func runExec(nodeName string, req execRequest) execResult {
	return runExecToWithCache(nodeName, req, nil, nil)
}

// runExecTo executes one datum attempt on the worker: materialize the
// shipped files, run the primary command (and, when it fails, the
// error-handling command in the same output directory), scan the output,
// and return the produced files. Mirrors the control plane's local
// attempt semantics (recovery, datum timeout, output
// scan) so a placed job's result is identical to a locally run one.
func runExecTo(nodeName string, req execRequest, live io.Writer) execResult {
	return runExecToWithCache(nodeName, req, live, nil)
}

// runExecToWithCache is runExecTo with an optional content-addressed input
// cache. CacheRef files are resolved from the cache and digest-verified;
// full-shipment files are digest-checked when a digest is present and
// stored best-effort for later attempts. Missing verified inputs abort the
// attempt before any container starts, reporting the missing digests so the
// control plane can retry with full bytes.
func runExecToWithCache(nodeName string, req execRequest, live io.Writer, c *cachepkg.Cache) execResult {
	return runExecToWithDownload(nodeName, req, live, c, nil, context.Background())
}

// runExecToWithDownload is runExecToWithCache with a streaming input
// downloader/context. Inputs are materialized one file at a time to atomic
// temp files with bounded buffers (or resolved via atomic verified cache
// copies) rather than buffered in memory.
func runExecToWithDownload(nodeName string, req execRequest, live io.Writer, c *cachepkg.Cache, dl *inputDownloader, ctx context.Context) execResult {
	dir, err := os.MkdirTemp("", "sandman-worker-*")
	if err != nil {
		return execResult{Error: err.Error()}
	}
	defer os.RemoveAll(dir)
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return execResult{Error: err.Error()}
	}
	tmpDir := filepath.Join(dir, "tmp")
	os.MkdirAll(tmpDir, 0o755)
	env := append([]string{}, req.Env...)
	env = append(env, "HOSTNAME="+nodeName) // the host's identity, visible to the transform
	mounts := []string{"-v", tmpDir + ":/tmp"}
	// The pipeline's customization volumes, mounted exactly as the control
	// plane's local executor does: /sandman/volumes/<name>. A host path is
	// the operator's to provide; emptyDir is a fresh per-attempt directory.
	for _, v := range req.Volumes {
		host := v.HostPath
		if v.EmptyDir || host == "" {
			host = filepath.Join(dir, "volumes", v.Name)
			os.MkdirAll(host, 0o755)
		}
		mounts = append(mounts, "-v", host+":/sandman/volumes/"+v.Name)
	}
	sideDirs := map[string]string{}
	var missingInputs []string
	for _, sd := range req.Sides {
		inDir := filepath.Join(dir, "in", sd.Name)
		if err := os.MkdirAll(inDir, 0o755); err != nil {
			return execResult{Error: err.Error()}
		}
		for _, f := range sd.Files {
			dst := filepath.Join(inDir, filepath.FromSlash(f.Path))
			missing, merr := materializeShippedFile(dst, f, materializeOptions{
				ctx:      ctx,
				cache:    c,
				fetcher:  dl,
				nodeName: nodeName,
			})
			if merr != nil {
				return execResult{Error: merr.Error()}
			}
			if missing {
				missingInputs = append(missingInputs, f.Digest)
			}
		}
		env = append(env, sd.Name+"=/sandman/in/"+sd.Name)
		mounts = append(mounts, "-v", inDir+":/sandman/in/"+sd.Name+":ro")
		sideDirs[sd.Name] = inDir
	}
	if len(missingInputs) > 0 {
		sort.Strings(missingInputs)
		return execResult{Error: "worker input cache miss", MissingInputs: missingInputs}
	}
	tr := &client.Transform{Image: req.Image, User: req.User, Workdir: req.Workdir}
	if req.Memory != "" || req.CPU > 0 {
		tr.ResourceLimits = &client.ResourceLimits{Memory: req.Memory, CPU: req.CPU}
	}
	if req.MemoryReservation != "" {
		tr.ResourceRequests = &client.ResourceRequests{Memory: req.MemoryReservation}
	}
	cname := req.Cname
	var timedOut atomic.Bool
	var jobDeadlineExpired atomic.Bool
	killAttemptContainers := func() {
		_ = exec.Command("docker", "kill", cname).Run()
		_ = exec.Command("docker", "kill", cname+"-err").Run()
	}
	var timeoutTimer *time.Timer
	if req.DatumTimeout != "" {
		if dur, err := time.ParseDuration(req.DatumTimeout); err == nil {
			timeoutTimer = time.AfterFunc(dur, func() {
				timedOut.Store(true)
				killAttemptContainers()
			})
		}
	}
	// Same rule as runDatumAttempt: a pending timer must not outlive the
	// attempt — a restart re-runs with the same container name, so a
	// stale timer would kill the restarted attempt's container.
	if timeoutTimer != nil {
		defer timeoutTimer.Stop()
	}
	// Whole-job deadline propagated by the coordinator: enforce it locally
	// even if the control plane's cancellation is delayed, and report a
	// distinct jobDeadlineExpired flag so the coordinator settles timeout
	// evidence deterministically.
	if req.DeadlineAt != "" {
		if at, err := time.Parse(time.RFC3339Nano, req.DeadlineAt); err == nil {
			remaining := time.Until(at)
			if remaining <= 0 {
				return execResult{TimedOut: true, JobDeadlineExpired: true, Error: "job deadline exceeded"}
			}
			deadlineTimer := time.AfterFunc(remaining, func() {
				timedOut.Store(true)
				jobDeadlineExpired.Store(true)
				killAttemptContainers()
			})
			defer deadlineTimer.Stop()
		}
	}
	// A cancelled/closed request context kills the attempt's containers so
	// an abandoned or timed-out coordinator request cannot leave work
	// running on the worker.
	watchStop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killAttemptContainers()
		case <-watchStop:
		}
	}()
	defer close(watchStop)
	// the attempt's combined output is captured alongside the runner's own
	// tail buffer: the tail is what a failure reason quotes, the capture is
	// what the control plane writes into the job's log
	var logBuf bytes.Buffer
	capture := io.Writer(&logBuf)
	if live != nil {
		capture = io.MultiWriter(&logBuf, live)
	}
	run := func(cname string, argv, stdin []string) (int, string, string, *float64) {
		if len(argv) == 0 && len(stdin) == 0 {
			// default entry point: copy every side's files to OUT
			code := 0
			for _, sd := range req.Sides {
				if c := copyDir(filepath.Join(dir, "in", sd.Name), outDir); c != 0 {
					code = c
				}
			}
			return code, "", "", nil
		}
		return runDatumContainer(tr, nodeName, cname, env, mounts, outDir, capture, argv, stdin, req.Gpus)
	}
	primaryCode, tail, imageDigest, cpu := run(cname, req.Cmd, req.Stdin)
	// without an error-handling command a nonzero primary exit fails the
	// datum (matching the local path): errCode carries the primary code
	// unless an ErrCmd runs and recovers the datum. Defaulting
	// to 0 here silently turned every container failure into a
	// success/recovered datum.
	errCode := primaryCode
	if primaryCode != 0 && (len(req.ErrCmd) > 0 || len(req.ErrStdin) > 0) {
		ec, et, edigest, ecpu := run(cname+"-err", req.ErrCmd, req.ErrStdin)
		errCode, tail = ec, tail+et
		if imageDigest == "" {
			imageDigest = edigest
		}
		if ecpu != nil {
			if cpu == nil {
				cpu = ecpu
			} else {
				sum := *cpu + *ecpu
				cpu = &sum
			}
		}
	}
	accepted := req.AcceptReturnCode != 0 && primaryCode == req.AcceptReturnCode
	if primaryCode == 0 || accepted || errCode == 0 {
		// symlink resolution for the output scan: /sandman/in/<side> maps
		// to this worker's materialized side dirs, /tmp to its temp dir;
		// the full-side view (/sandman/view) is not shipped to remote
		// hosts, so links into it resolve nowhere.
		link := func(target string) string {
			for _, prefix := range []string{"/sandman/in/", "/sandman/view/"} {
				if strings.HasPrefix(target, prefix) {
					rest := strings.TrimPrefix(target, prefix)
					name, file, hasFile := strings.Cut(rest, "/")
					base := sideDirs[name]
					if base == "" {
						return ""
					}
					if !hasFile {
						return base // the whole side (a directory symlink)
					}
					return filepath.Join(base, filepath.FromSlash(file))
				}
			}
			if strings.HasPrefix(target, "/tmp/") {
				return filepath.Join(tmpDir, filepath.FromSlash(strings.TrimPrefix(target, "/tmp/")))
			}
			return ""
		}
		var outputs []shipFile
		if err := store.WalkFiles(outDir, link, func(rel string, data []byte) error {
			outputs = append(outputs, shipFile{Path: rel, Data: data})
			return nil
		}); err != nil {
			return execResult{PrimaryCode: primaryCode, ErrCode: errCode, Tail: tail, TimedOut: timedOut.Load(), JobDeadlineExpired: jobDeadlineExpired.Load(), ImageDigest: imageDigest, Error: "scan output: " + err.Error(), Log: shippedLog(logBuf.String()), CPUSeconds: cpu}
		}
		if len(tail) > 2000 {
			tail = tail[len(tail)-2000:]
		}
		return execResult{PrimaryCode: primaryCode, ErrCode: errCode, Tail: tail, TimedOut: timedOut.Load(), JobDeadlineExpired: jobDeadlineExpired.Load(), ImageDigest: imageDigest, Outputs: outputs, Log: shippedLog(logBuf.String()), CPUSeconds: cpu}
	}
	if len(tail) > 2000 {
		tail = tail[len(tail)-2000:]
	}
	return execResult{PrimaryCode: primaryCode, ErrCode: errCode, Tail: tail, TimedOut: timedOut.Load(), JobDeadlineExpired: jobDeadlineExpired.Load(), ImageDigest: imageDigest, Log: shippedLog(logBuf.String()), CPUSeconds: cpu}
}

// execOnHost pushes one datum attempt to a worker and decodes the result.
// The call is cancelled when the job is cancelled and bounded by a
// deadline: a hung or partitioned worker must fail the attempt (crashing
// the pipeline) instead of wedging the job's gate forever
// while cancelJob finds no local container to kill.
func (d *daemon) execOnHost(ctx context.Context, h *execHost, req execRequest) (res execResult, err error) {
	body, finishBody, err := newExecRequestBody(req)
	if err != nil {
		return execResult{}, err
	}
	defer func() {
		finErr := finishBody()
		if err == nil && !streamedExecRequestError(finErr) {
			res = execResult{}
			err = finErr
		}
	}()
	// the operator's DatumTimeout is the declared per-datum bound; without
	// one, a generous cap keeps a black-holed worker from holding the
	// pipeline gate indefinitely (legit long datums set DatumTimeout)
	timeout := 1 * time.Hour
	if d, err := time.ParseDuration(req.DatumTimeout); err == nil && d > 0 && d < timeout {
		timeout = d
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://"+h.Addr+"/exec", body)
	if err != nil {
		return execResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	applyWorkerToken(httpReq, d.workerToken)
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return execResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return execResult{}, fmt.Errorf("host %s: status %d: %s", h.Name, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return execResult{}, err
	}
	if len(res.MissingInputs) > 0 {
		return res, &execCacheMissError{Digests: res.MissingInputs}
	}
	if res.Error != "" {
		return execResult{}, errors.New(res.Error)
	}
	return res, nil
}

// ---- remote services ----

// serviceStartRequest asks a worker to keep one service container alive
// serving the shipped input files.
type serviceStartRequest struct {
	Name         string     `json:"name"`
	Image        string     `json:"image,omitempty"`
	Cmd          []string   `json:"cmd,omitempty"`
	Stdin        []string   `json:"stdin,omitempty"`
	Env          []string   `json:"env"`
	InternalPort int        `json:"internalPort"`
	Files        []shipFile `json:"files,omitempty"`
}

// serviceRefreshRequest replaces a running service's served input files.
type serviceRefreshRequest struct {
	Name  string     `json:"name"`
	Files []shipFile `json:"files,omitempty"`
}

type serviceStopRequest struct {
	Name string `json:"name"`
}

// workerService tracks one container the worker keeps alive: the host
// directory the container serves.
type workerService struct {
	dir string
}

// workerServicesMu/workerServices are the worker process's own live-service
// registry: `sandman worker` has no daemon instance, so this is worker-role
// process state, not daemon control-plane state.
var (
	workerServicesMu sync.Mutex
	workerServices   = map[string]*workerService{}
)

// runRemoteService starts a detached service container: the input files
// are materialized into a host directory mounted at /sandman/in, and the
// internal port is published on the worker's host address so the control
// plane can proxy to it. The returned digest is the immutable image the
// service runs (empty when the runtime exposes none), so the control plane
// can record the evidence.
func runRemoteService(req serviceStartRequest) (string, error) {
	return runRemoteServiceWithDownloader(req, nil, context.Background())
}

// runRemoteServiceWithDownloader is runRemoteService with streaming input
// downloads from the control plane.
func runRemoteServiceWithDownloader(req serviceStartRequest, dl *inputDownloader, ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "sandman-svc-*")
	if err != nil {
		return "", err
	}
	if err := materializeShippedFiles(dir, req.Files, materializeOptions{ctx: ctx, fetcher: dl}); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	image := req.Image
	if image == "" {
		image = "alpine"
	}
	args := []string{"run", "-d", "--name", req.Name,
		"-p", fmt.Sprintf("%d:%d", req.InternalPort, req.InternalPort),
		"-v", dir + ":/sandman/in",
		"-v", outDir + ":/sandman/out",
	}
	for _, e := range req.Env {
		args = append(args, "-e", e)
	}
	if len(req.Stdin) > 0 {
		args = append(args, "-i")
	}
	args = append(args, "-w", "/sandman/out", image)
	args = append(args, req.Cmd...)
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		if isProvisioningError(string(out)) {
			return "", fmt.Errorf("provisioning failed: %s", strings.TrimSpace(string(out)))
		}
		return "", fmt.Errorf("docker run: %s", strings.TrimSpace(string(out)))
	}
	workerServicesMu.Lock()
	workerServices[req.Name] = &workerService{dir: dir}
	workerServicesMu.Unlock()
	// The image is local now. A missing repo digest is explicit unknown:
	// the service still runs, but the worker does not fabricate evidence.
	digest := ""
	if resolved, derr := (containerRunner{}).ImageDigest(image); derr == nil {
		digest = resolved
	}
	return digest, nil
}

// refreshRemoteServiceWithDownloader replaces the running service's served
// input with the shipped files, streaming downloads from the control plane
// when available: the container's mount reflects them immediately, so the
// service serves the new revision without a restart.
func refreshRemoteServiceWithDownloader(req serviceRefreshRequest, dl *inputDownloader, ctx context.Context) error {
	workerServicesMu.Lock()
	svc, ok := workerServices[req.Name]
	workerServicesMu.Unlock()
	if !ok {
		return fmt.Errorf("no service %q on this host", req.Name)
	}
	// clear the served directory's CONTENTS, never the directory itself:
	// svc.dir is the container's bind-mount root, and replacing the
	// directory inode would orphan the mount (the container keeps serving
	// the deleted tree — the refresh must reach it)
	entries, err := os.ReadDir(svc.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(svc.dir, e.Name())); err != nil {
			return err
		}
	}
	return materializeShippedFiles(svc.dir, req.Files, materializeOptions{ctx: ctx, fetcher: dl})
}

// stopRemoteService removes the service container and its materialized
// input; the control plane's proxy then fails to connect and the service
// is gone.
func stopRemoteService(name string) {
	workerServicesMu.Lock()
	svc, ok := workerServices[name]
	delete(workerServices, name)
	workerServicesMu.Unlock()
	if !ok {
		return
	}
	exec.Command("docker", "rm", "-f", name).Run()
	os.RemoveAll(svc.dir)
}
