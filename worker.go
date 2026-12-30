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
	"strconv"
	"strings"
	"syscall"
	"time"

	"sandman/internal/cli"
	"sandman/internal/execution"
	"sandman/internal/hoststats"
	"sandman/internal/peer"
	"sandman/internal/worker"
	"sandman/internal/worker/fleet"
)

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
	cacheDir, cacheMaxBytes, cacheMaxAge, cacheFlagErr := worker.CacheFlags(fs)
	if cacheFlagErr != nil {
		fmt.Fprintf(os.Stderr, "sandman worker: cache config: %v\n", cacheFlagErr)
		os.Exit(2)
	}
	if cli.HandleLegacyHelp(fs, args) {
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
	workerCache, err := worker.OpenCache(*cacheDir, *cacheMaxBytes, *cacheMaxAge)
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
			if c := peer.DiscoverDaemon(3 * time.Second); c != "" {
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
	dl := worker.NewDownloader(*control, func(req *http.Request) {
		controlAuth.apply(req)
		applyWorkerToken(req, workerToken)
	})
	services := worker.Services{Downloader: dl}
	drainTracker := worker.NewTracker()
	mux.HandleFunc("POST /exec", workerExecHandler(workerToken, worker.Executor{Name: *name, Cache: workerCache, Downloader: dl, Tracker: drainTracker}))
	// remote service support: the control plane asks the worker
	// to keep a service container alive serving a materialized input
	// directory; the control-plane host proxies its external port to
	// host:internal, so clients never need this worker's address.
	mux.HandleFunc("POST /service", func(w http.ResponseWriter, r *http.Request) {
		if !drainTracker.CanAccept() {
			drainTracker.WriteDraining(w)
			return
		}
		var req execution.ServiceStartRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		digest, err := services.Start(r.Context(), req)
		if err != nil {
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]string{"ok": "true", "imageDigest": digest})
	})
	mux.HandleFunc("POST /service/refresh", func(w http.ResponseWriter, r *http.Request) {
		var req execution.ServiceRefreshRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := services.Refresh(r.Context(), req); err != nil {
			writeJSON(w, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]string{"ok": "true"})
	})
	mux.HandleFunc("DELETE /service", func(w http.ResponseWriter, r *http.Request) {
		var req execution.ServiceStopRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		services.Stop(req.Name)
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
				routeConn(c, apiConns, peer.Backend{
					Version: Version, DockerVersion: dockerVersion,
					Name: *name,
					Nodes: func(w *bufio.Writer) {
						// a worker has no peer registry; an empty reply
						// ends the daemon's registry-gossip dial cleanly
						_ = peer.WriteLine(w, "NODES", "0")
					},
					Stats: func(w *bufio.Writer) {
						// no background cpu ticker on the worker: sample
						// a short window on demand so the dashboard's
						// host-cpu column has a real number
						prev := hoststats.ReadCPU()
						time.Sleep(300 * time.Millisecond)
						writeStatsReply(w, hoststats.BusyDelta(prev, hoststats.ReadCPU()))
					},
				}.Serve)
			})
		}
	}()

	// Advertise in mDNS only when the worker is reachable off-host
	// (-advertise set): the fleet discovers execution hosts the same way it
	// discovers control planes, and the advertised addr is what consumers
	// dial (never a loopback/bridge browse address). A loopback worker has
	// nothing to advertise.
	if *advertise != "" {
		srv, err := peer.Advertise(*name, *port, "worker", *advertise, Version, dockerVersion())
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
		drainTracker.BeginDrain()
		active, _ := drainTracker.Snapshot()
		fmt.Fprintf(os.Stderr, "sandman worker %s: graceful shutdown: draining %d in-flight exec request(s) (grace %s)\n", *name, active, *shutdownGrace)
		graceCtx, graceCancel := context.WithTimeout(context.Background(), *shutdownGrace)
		drained := drainTracker.Wait(graceCtx)
		graceCancel()
		if !drained {
			killed := drainTracker.KillActive()
			fmt.Fprintf(os.Stderr, "sandman worker %s: shutdown grace elapsed: killed %d active container(s)\n", *name, killed)
			settleCtx, settleCancel := context.WithTimeout(context.Background(), 5*time.Second)
			drainTracker.Wait(settleCtx)
			settleCancel()
		}
		services.StopAll()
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
		} else if err := reportHostCache(*control, *name, fleet.ReportFrom(workerCache), controlAuth, workerToken); err != nil {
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

// workerExecHandler authenticates requests before decoding any execution payload.
func workerExecHandler(token string, executor worker.Executor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !workerTokenOK(r, token) {
			rejectWorkerToken(w)
			return
		}
		executor.ServeHTTP(w, r)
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

// reportHostCache pushes a cache report from a worker to the control plane.
func reportHostCache(control, name string, report hostCacheReport, auth authConfig, workerToken string) error {
	report.Name = name
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", strings.TrimRight(control, "/")+"/api/v1/hosts/cache", bytes.NewReader(body))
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

func deregisterHost(control, name string, auth authConfig, workerToken string) error {
	if strings.TrimSpace(control) == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodDelete,
		strings.TrimRight(control, "/")+"/api/v1/hosts/"+name, nil)
	if err != nil {
		return err
	}
	auth.apply(req)
	applyWorkerToken(req, workerToken)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(http.MaxBytesReader(nil, resp.Body, 512))
		return &workerDeregisterError{Status: resp.StatusCode, Body: strings.TrimSpace(buf.String())}
	}
	return nil
}

type workerDeregisterError struct {
	Status int
	Body   string
}

func (e *workerDeregisterError) Error() string {
	if e.Body == "" {
		return "host deregister failed"
	}
	return "host deregister failed: " + e.Body
}

// execOnHost pushes one datum attempt to a worker and decodes the result.
// The call is cancelled when the job is cancelled and bounded by a
// deadline: a hung or partitioned worker must fail the attempt (crashing
// the pipeline) instead of wedging the job's gate forever
// while cancelJob finds no local container to kill.
func (d *daemon) execOnHost(ctx context.Context, h *execHost, req execution.ExecRequest) (res execution.ExecResult, err error) {
	body, finishBody, err := execution.NewRequestBody(req)
	if err != nil {
		return execution.ExecResult{}, err
	}
	defer func() {
		finErr := finishBody()
		if err == nil && !execution.StreamedRequestError(finErr) {
			res = execution.ExecResult{}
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
		return execution.ExecResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	applyWorkerToken(httpReq, d.workerToken)
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return execution.ExecResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return execution.ExecResult{}, fmt.Errorf("host %s: status %d: %s", h.Name, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return execution.ExecResult{}, err
	}
	if len(res.MissingInputs) > 0 {
		return res, &execCacheMissError{Digests: res.MissingInputs}
	}
	if res.Error != "" {
		return execution.ExecResult{}, errors.New(res.Error)
	}
	return res, nil
}
