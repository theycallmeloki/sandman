package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/grandcat/zeroconf"
	"sandman/client"
	"sandman/internal/cli"
	"sandman/internal/hoststats"
	"sandman/internal/migrations"
	"sandman/internal/peer"
	"sandman/internal/runner"
	"sandman/internal/store"
)

// dockerVerOnce/dockerVer memoize the host's docker server version: a
// write-once environment probe shared by the daemon, the worker, and CLI
// commands. It is not daemon runtime state (no per-instance semantics).
var (
	dockerVerOnce sync.Once
	dockerVer     string
)

func dockerVersion() string {
	dockerVerOnce.Do(func() {
		out, err := exec.Command("docker", "version", "--format", "{{.Server.Version}}").Output()
		if err != nil {
			dockerVer = "?"
		} else {
			dockerVer = strings.TrimSpace(string(out))
		}
	})
	return dockerVer
}

// pruneOrphans removes containers a previous instance of THIS daemon left
// behind (a daemon crash cannot run the kill-on-disconnect path). The
// sandman.node label scopes the prune so a daemon never touches jobs a
// sibling daemon owns on a shared dockerd.
func pruneOrphans(node string) {
	out, err := exec.Command("docker", "ps", "-a", "--filter", "label=sandman.node="+node, "--format", "{{.ID}}").Output()
	if err != nil {
		log.Printf("orphan scan: %v", err)
		return
	}
	for _, id := range strings.Fields(string(out)) {
		if err := exec.Command("docker", "rm", "-f", id).Run(); err != nil {
			log.Printf("orphan prune %s: %v", id, err)
			continue
		}
		log.Printf("pruned orphan job container %s", id)
	}
}

// daemon is the node side of the fabric: it advertises itself, browses for
// peers, serves jobs over one TCP port, and hosts the HTTP API on the same
// port (connections are routed by their first bytes).
//
// Control-plane state is durable on disk under the state directory and
// reloaded on restart: after a full restart every pipeline returns to its
// persisted state (running unless stopped/failed), and every repo and
// commit remains inspectable without recreation — pipeline definitions,
// repo membership, and commit metadata are persisted and shared, so a
// single-instance restart requires no recreation of any state. Only
// in-flight work is lost; committed data and pipeline definitions
// survive.
type daemon struct {
	reg     *peer.Registry
	state   string
	name    string
	store   *store.Store
	syncIdx uint64
	cpuBusy atomic.Uint64 // host cpu busy percent * 1000, sampled each tick

	// runner is the execution backend: the container backend by default;
	// -runner process selects the local-process backend.
	runner runner.Runner
	// jobRetention is how long terminal job in/out scratch is kept; the
	// hourly sweep removes older trees. Zero disables automatic pruning.
	// jobViewRetention separately bounds the inode-heavy view/datum/tmp
	// trees of terminal jobs. Job records, logs, and repo commits are never
	// removed by retention.
	jobRetention     time.Duration
	jobViewRetention time.Duration
	retentionMu      sync.Mutex
	// artifactMu serializes durable job artifact manifest/blob updates
	// (declaration, terminal capture, lazy capture on retrieval).
	artifactMu sync.Mutex
	// stateChanged broadcasts control-plane state transitions (job
	// records, commit finishes, pipeline states) to the server-side
	// blocking waits.
	stateChanged notifier

	// metrics accumulates the instrumented operations' runtime
	// observability.
	metrics metricsStore
	// incrementalScanProbe is an optional test hook invoked whenever the
	// incremental explanation consults the bounded job-history scan. Nil in
	// production.
	incrementalScanProbe func(records int, truncated bool)
	// audit appends the mutation trail (audit.go): every instrumented
	// POST/PUT/DELETE/PATCH lands as one JSONL record under the state
	// dir. Its mutex serializes concurrent appends.
	audit auditLog
	// metricCounts caches the fleet state gauges (jobs/pipelines by
	// state, hosts, GPUs) so scrapes don't rescan the state directory on
	// every poll.
	metricCounts countsCache

	// cronTickers are the live cron-input schedules, keyed by the cron
	// repository (so pipeline updates never restart the clock); the
	// cancel functions stop the ticker goroutines.
	cronMu      sync.Mutex
	cronTickers map[string]cronTicker

	// running is the single live-job registry: running job ids to their
	// lifecycle handles (cancel, containers) and — while the job executes
	// — their jobExec context for the datum API (restart). Both
	// live and die under jobsMu; a job appears here at spawn and leaves
	// when it settles.
	jobsMu  sync.Mutex
	running map[string]*runningJob

	// text is the fabric text-protocol backend (NODES/STATS/RUN) served
	// on the same port as the HTTP API (see peer.Backend).
	text peer.Backend

	// hosts is the registered execution-host fleet, scheduled on by
	// placement label. Ephemeral: workers re-register on a heartbeat, so
	// no durable state is needed.
	hosts *hostRegistry

	// mcp is the Model Context Protocol endpoint server.
	mcpMu sync.Mutex
	mcp   *mcpServer

	// contextPack is the optional directory of a declarative context pack
	// exposed read-only through MCP. Empty means the context tools report a
	// configuration error; the pack is loaded per call so drift is observed.
	contextPack string

	// auth gates the HTTP surface (API, MCP, dashboard) when enabled; the
	// zero value leaves the port open, preserving the trusted-LAN default.
	// auth.Mode selects disabled, legacy-basic, or rbac.
	auth authConfig

	// identityMu serializes identity record writes under identity/ and the
	// access-binding document; sessionsMu guards the ephemeral in-memory
	// local session map (never persisted or backed up).
	identityMu sync.Mutex
	sessionsMu sync.Mutex
	sessions   map[string]*localSessionEntry
	// Bounded session policy overrides for tests/embeddable daemons; zero
	// values use the ADR defaults (12h absolute, 30m idle, bounded caps).
	sessionTTL          time.Duration
	sessionIdle         time.Duration
	sessionCap          int
	sessionPerPrincipal int

	// oidcMu guards in-memory OIDC login transactions, discovery/JWKS
	// caches, and invite-redeem rate limiting (never persisted).
	oidcMu        sync.Mutex
	oidcTx        map[string]*oidcLoginTx
	oidcDiscovery map[string]*oidcDiscoveryCache
	oidcJWKS      map[string]*oidcJWKSCache
	oidcRate      map[string]*oidcRateWindow
	oidcClient    *http.Client

	// trustedTLSProxy indicates an explicitly configured TLS-terminating
	// reverse proxy (opt-in via daemon configuration/tests); when set,
	// X-Forwarded-Proto: https is honored for Secure cookie issuance.
	trustedTLSProxy bool

	// workerToken gates worker host registration and the workers' direct
	// exec endpoint when set; empty preserves the trusted-LAN default. It
	// is shared with workers via SANDMAN_WORKER_TOKEN and only covers those
	// two worker-facing protocols, not the rest of the HTTP API.
	workerToken string

	// rt is this daemon's mutable runtime state (locks, rebuildable
	// indexes, claim registries, fault seams, counters). See
	// runtime_state.go; runtime() initializes it lazily so directly
	// constructed daemons behave like the production constructor.
	rtOnce sync.Once
	rt     runtimeState

	// healthMu guards the durable health tracker (last successful backup,
	// failed metadata write counter). See health.go.
	healthMu sync.Mutex
	health   healthState
}

func (d *daemon) getMCP() *mcpServer {
	d.mcpMu.Lock()
	defer d.mcpMu.Unlock()
	if d.mcp == nil {
		d.mcp = newMCPServer(d)
	}
	return d.mcp
}

// guard runs a daemon-owned goroutine body with panic recovery: an
// unrecovered panic in any of them would kill the process and every
// in-flight job. The panic is logged with its stack and the goroutine
// degrades locally (its connection or job is abandoned; the daemon
// continues).
func guard(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("sandmand: panic in daemon goroutine: %v\n%s", r, debug.Stack())
		}
	}()
	fn()
}

// migrateMetadataAtStartup applies the persisted metadata schema migrations
// for stateDir through the built-in registry. It is the daemon's startup hook:
// older state advances through ordered, idempotent migrations, current state
// is a no-op, and newer or unsupported state is refused before the daemon
// recovers or serves anything.
func migrateMetadataAtStartup(stateDir string) (*migrations.Result, error) {
	res, err := migrations.Apply(stateDir, migrations.Options{})
	if err != nil {
		return res, err
	}
	if len(res.Steps) > 0 {
		log.Printf("sandmand: applied %d metadata migration step(s)", len(res.Steps))
	}
	if res.RecoveredInterrupted {
		log.Printf("sandmand: recovered an interrupted metadata migration")
	}
	return res, nil
}

func cmdDaemon(args []string) {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	port := fs.Int("port", peer.DefaultPort, "TCP listen port")
	name := fs.String("name", sanitizeName(hostname()), "advertised instance name")
	state := fs.String("state", cli.DefaultState(), cli.StateFlagHelp)
	backend := fs.String("runner", "container", "execution backend: container (default) or process")
	jobRetention := fs.Duration("job-retention", defaultJobRetention, "delete terminal job in/out scratch older than this; 0 disables")
	jobViewRetention := fs.Duration("job-view-retention", defaultJobViewRetention, "delete terminal job view/datum/tmp scratch older than this; 0 disables")
	authMode := fs.String("auth-mode", "", "auth mode: disabled, legacy-basic, or rbac (default $SANDMAN_AUTH_MODE; inferred from Basic Auth credentials when empty)")
	authUser := fs.String("auth-user", "", "HTTP Basic Auth user (default $SANDMAN_AUTH_USER; empty disables auth)")
	authPass := fs.String("auth-password", "", "HTTP Basic Auth password (default $SANDMAN_AUTH_PASSWORD; prefer the env or -auth-password-file)")
	authPassFile := fs.String("auth-password-file", "", "read the HTTP Basic Auth password from a file (default $SANDMAN_AUTH_PASSWORD_FILE)")
	contextPack := fs.String("context-pack", "", "directory of a context pack served read-only through MCP (optional)")
	bind := fs.String("bind", "", "listen address (default all interfaces; use 127.0.0.1 for loopback only)")
	noMDNS := fs.Bool("no-mdns", false, "disable mDNS advertisement and browsing")
	shutdownPolicy := fs.String("shutdown-policy", shutdownPolicyCancel, "graceful shutdown policy: cancel (kill in-flight jobs now) or drain (wait up to -shutdown-timeout)")
	shutdownTimeout := fs.Duration("shutdown-timeout", 15*time.Second, "graceful shutdown drain/cancel wait before closing the API")
	if cli.HandleLegacyHelp(fs, args) {
		return
	}
	fs.Parse(args)
	if !validShutdownPolicy(*shutdownPolicy) {
		log.Fatalf("shutdown-policy: must be %q or %q", shutdownPolicyCancel, shutdownPolicyDrain)
	}
	if *shutdownTimeout <= 0 {
		log.Fatalf("shutdown-timeout: must be positive")
	}
	auth, err := authFromEnvMode(*authUser, *authPass, *authPassFile, *authMode)
	if err != nil {
		log.Fatalf("auth: %v", err)
	}

	if *jobRetention < 0 {
		log.Fatalf("job-retention: must be zero or positive")
	}
	if *jobViewRetention < 0 {
		log.Fatalf("job-view-retention: must be zero or positive")
	}
	if err := os.MkdirAll(filepath.Join(*state, "jobs"), 0o755); err != nil {
		log.Fatalf("state dir: %v", err)
	}
	// Advance persisted metadata schema versions before any recovery/loading
	// path reads state. Newer-version state is refused explicitly; a failed
	// migration aborts startup rather than serving partially migrated state.
	if _, err := migrateMetadataAtStartup(*state); err != nil {
		log.Fatalf("sandmand: metadata migration: %v", err)
	}
	// tighten secret material written by an earlier release (0755 dir,
	// 0644 files); a missing store is normal and never fails startup
	store.HardenSecretStore(*state)
	d := &daemon{reg: peer.NewRegistry(*state, *name), state: *state, name: *name, store: store.New(*state), hosts: newHostRegistry(30 * time.Second), runner: runner.Container{}, jobRetention: *jobRetention, jobViewRetention: *jobViewRetention, running: map[string]*runningJob{}, auth: auth, workerToken: workerTokenFromEnv(), contextPack: *contextPack}
	// initialize the daemon-owned runtime state before any goroutine can
	// touch it; directly constructed daemons (tests, helpers) use the same
	// accessor lazily.
	d.runtime()
	if err := d.validateAuthStartup(); err != nil {
		log.Fatalf("sandmand: %v", err)
	}
	d.text = peer.Backend{Version: Version, DockerVersion: dockerVersion, Name: *name, Nodes: d.handleNodes, Stats: d.handleStats, Run: d.handleRun}
	switch auth.effectiveMode() {
	case client.AuthModeLegacyBasic:
		log.Printf("sandmand: auth mode legacy-basic (HTTP Basic Auth required for the API, MCP, and dashboard)")
	case client.AuthModeRBAC:
		log.Printf("sandmand: auth mode rbac (authenticated principals and deny-by-default authorization enabled)")
	default:
		log.Printf("sandmand: auth mode disabled (trusted-LAN; no authentication or authorization)")
	}
	if d.workerToken != "" {
		log.Printf("sandmand: worker token required for host registration and worker exec")
	}
	d.store.SetOnFinish(func() { d.stateChanged.signal() })
	if *backend == "process" {
		d.runner = &runner.Process{}
	}
	if err := d.reg.LoadStatic(); err != nil {
		log.Printf("peers file: %v", err)
	}
	// the internal pipeline-specification repository exists for the life
	// of the daemon; a restart finds it already there.
	if err := d.ensureDerivedRepo("spec"); err != nil {
		log.Fatalf("sandmand: create spec repo: %v", err)
	}
	pruneOrphans(*name)
	d.markStaleJobsFailed() // jobs running in a previous daemon died with it
	// One ordered recovery pass: transactions roll back, indexes rebuild
	// (the subscriber index sees the final fleet), orphan records surface,
	// background work resumes, operation journals replay, trigger
	// deliveries reconcile, and pending commit deliveries fire once.
	d.runStartupRecovery()
	d.reconcileReplication() // best-effort idempotent replication recovery; never blocks startup
	d.startJobRetention()    // terminal job scratch is not authoritative; bound it
	d.startBackupScheduler()
	d.startConnectorScheduler()
	d.startNotificationDispatcher()
	d.startEventDispatcher()
	d.startDiskPressureMonitor()
	if _, err := d.capacityManager(); err != nil {
		log.Fatalf("sandmand: capacity config: %v", err)
	}
	d.startCapacityMonitor()
	if _, err := d.objectStoreManager(); err != nil {
		log.Fatalf("sandmand: object store config: %v", err)
	}

	if !*noMDNS {
		server, err := peer.Advertise(*name, *port, "daemon", "", Version, dockerVersion())
		if err != nil {
			log.Printf("mDNS advertise failed (continuing without): %v", err)
		} else {
			defer server.Shutdown()
		}
	}

	// Discovery maintenance, every 5s: a short one-shot browse with a fresh
	// resolver. Long-lived zeroconf resolvers on a shared 5353 (server +
	// resolver in one process, transient clients churning) go stale after a
	// while and silently stop receiving announcements; a fresh resolver per
	// tick is cheap and always works.
	go guard(func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		var last hoststats.CPUSample
		haveLast := false
		for range t.C {
			// host-wide cpu utilization, delta since the previous tick
			cur := hoststats.ReadCPU()
			if haveLast {
				d.cpuBusy.Store(hoststats.BusyDelta(last, cur))
			}
			last, haveLast = cur, true

			if !*noMDNS {
				ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
				ch := make(chan *zeroconf.ServiceEntry, 64)
				go peer.Browse(ctx, ch)
				for e := range ch {
					d.reg.MergeMDNS(e)
				}
				cancel()
			}
			_ = d.reg.LoadStatic() // Keep the last known peers if a reload fails.
			d.reg.Prune()
			d.reg.WriteSnapshot()
			d.syncOnce()
		}
	})

	listenAddr := fmt.Sprintf(":%d", *port)
	if *bind != "" {
		listenAddr = net.JoinHostPort(*bind, strconv.Itoa(*port))
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		log.Fatalf("listen %s: %v", listenAddr, err)
	}
	log.Printf("sandmand %q on %s docker=%s", *name, listenAddr, dockerVersion())

	// The HTTP API shares this port with the text protocol. HTTP conns are
	// routed to http.Server (keep-alive friendly) via a channel listener;
	// the text protocol keeps its own per-connection handler.
	apiConns := make(chan net.Conn)
	apiSrv := &http.Server{
		Handler:           d.apiHandler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go apiSrv.Serve(&chanListener{ch: apiConns, done: make(chan struct{})})

	// On SIGTERM/SIGINT, shut down gracefully: announce the mDNS goodbye
	// (deferred srv.Shutdown on return), cancel every in-flight job so its
	// containers are killed and its record settles as killed, drain the
	// API server, close the listener, and return. A plain os.Exit would
	// abandon running job containers — pruneOrphans docker rm -f's them at
	// next start, destroying in-progress work on every restart.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		d.beginShutdown(*shutdownPolicy, *shutdownTimeout)
		log.Printf("sandmand: graceful shutdown starting: policy=%s timeout=%s inFlight=%d",
			*shutdownPolicy, *shutdownTimeout, d.countRunningJobs())
		d.shutdownJobs(*shutdownPolicy, *shutdownTimeout)
		if n := d.countRunningJobs(); n > 0 {
			log.Printf("sandmand: shutdown timeout with %d job(s) still settling", n)
		}
		d.stopBackupScheduler()
		d.stopConnectorScheduler()
		drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := apiSrv.Shutdown(drainCtx); err != nil {
			log.Printf("sandmand: api drain: %v", err)
		}
		ln.Close()
		d.finishShutdown()
		log.Printf("sandmand: graceful shutdown complete: state=%s", d.shutdownStatus().State)
	}()

	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				<-shutdownDone
				return // graceful shutdown closed the listener
			}
			// transient accept failure: log and back off rather than
			// busy-spinning at 100% CPU with no diagnostic
			log.Printf("sandmand: accept: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go guard(func() { d.serveConn(c, apiConns) })
	}
}

// syncOnce pulls one known peer's registry over the wire and merges it,
// round-robin across peers per tick. mDNS bootstrap + TCP gossip: any peer
// learned by any daemon propagates fleet-wide within a few ticks, even when
// the kernel's shared-5353 multicast hashing starves a specific peer pair.
func (d *daemon) syncOnce() {
	peers := d.reg.List()
	if len(peers) == 0 {
		return
	}
	idx := int(atomic.AddUint64(&d.syncIdx, 1)-1) % len(peers)
	p := peers[idx]
	if p.Source == "local" {
		return // ourselves; next tick advances the index
	}
	conn, err := net.DialTimeout("tcp", p.Addr, 2*time.Second)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	if peer.WriteLine(w, "HELLO", peer.ProtoVersion) != nil {
		return
	}
	if ok, err := peer.ReadLine(r); err != nil || len(ok) == 0 || ok[0] != "OK" {
		return
	}
	if peer.WriteLine(w, "NODES") != nil {
		return
	}
	head, err := peer.ReadLine(r)
	if err != nil || len(head) != 2 || head[0] != "NODES" {
		return
	}
	n, _ := strconv.Atoi(head[1])
	for i := 0; i < n; i++ {
		tok, err := peer.ReadLine(r)
		if err != nil {
			return
		}
		if len(tok) < 3 || tok[0] != "NODE" {
			continue
		}
		docker := "-"
		if len(tok) > 3 {
			docker = tok[3]
		}
		role := ""
		if len(tok) > 5 {
			role = tok[5] // appended last: old peers omit it
		}
		ver := ""
		if len(tok) > 6 {
			ver = tok[6]
		}
		d.reg.MergeSync(tok[1], tok[2], docker, role, ver)
	}
}

func (d *daemon) handleNodes(w *bufio.Writer) {
	_ = d.reg.LoadStatic() // Keep the last known peers if a reload fails.
	d.reg.Prune()
	peers := d.reg.List()
	if err := peer.WriteLine(w, "NODES", strconv.Itoa(len(peers))); err != nil {
		return
	}
	for _, p := range peers {
		ver := p.Version
		if ver == "" {
			ver = "-"
		}
		if err := peer.WriteLine(w, "NODE", p.Name, p.Addr, p.Docker, p.Source, p.Role, ver); err != nil {
			return
		}
	}
}

// handleStats answers a STATS request with the node's running containers and
// their live resource usage: "STATS <n>" then n JSON lines, one per
// container. The docker CLI supplies the numbers; this relays them as a
// stable schema the fleet can consume (Rule of Representation).
func (d *daemon) handleStats(w *bufio.Writer) {
	writeStatsReply(w, d.cpuBusy.Load())
}

// writeStatsReply streams a node's STATS reply: "STATS <n> <hostJSON>" then
// n container JSON lines. Shared by the daemon (which passes its tick-sampled
// cpuBusy) and the worker's text protocol (which samples on demand).
func writeStatsReply(w *bufio.Writer, cpuBusy uint64) {
	// docker stats samples all running containers and takes a few seconds
	// on a busy node — give each call its own generous deadline.
	psCtx, psCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer psCancel()
	statsCtx, statsCancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer statsCancel()

	type psLine struct {
		ID, Names, Image, State, Status string
	}
	var conts []psLine
	// --no-trunc: docker ps shortens IDs, but docker stats reports full IDs —
	// the join must match on the full 64-char id.
	if out, err := exec.CommandContext(psCtx, "docker", "ps", "--no-trunc", "--format", "{{json .}}").Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line == "" {
				continue
			}
			var c psLine
			if json.Unmarshal([]byte(line), &c) == nil {
				conts = append(conts, c)
			}
		}
	}

	type statsLine struct {
		Container, CPUPerc, MemUsage, MemPerc, PIDs string
	}
	byID := map[string]peer.ContainerInfo{}
	if out, err := exec.CommandContext(statsCtx, "docker", "stats", "--no-stream", "--format", "{{json .}}").Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line == "" {
				continue
			}
			var s statsLine
			if json.Unmarshal([]byte(line), &s) != nil {
				continue
			}
			var c peer.ContainerInfo
			c.CPU, _ = strconv.ParseFloat(strings.TrimSuffix(s.CPUPerc, "%"), 64)
			c.MemBytes, c.MemLimit = peer.ParseMemUsage(s.MemUsage)
			c.MemPerc, _ = strconv.ParseFloat(strings.TrimSuffix(s.MemPerc, "%"), 64)
			c.PIDs, _ = strconv.Atoi(s.PIDs)
			byID[s.Container] = c
		}
	}

	// Host-level facts ride in the STATS header: cpu count, real memory
	// totals, and host-wide cpu utilization (sampled over the 5s tick).
	type hostStats struct {
		Cpus     int     `json:"cpus"`
		MemTotal uint64  `json:"memTotal"`
		MemUsed  uint64  `json:"memUsed"`
		CPUBusy  float64 `json:"cpuBusy"`
	}
	memTotal, memUsed := hoststats.ReadMemory()
	host, _ := json.Marshal(hostStats{
		Cpus:     runtime.NumCPU(),
		MemTotal: memTotal,
		MemUsed:  memUsed,
		CPUBusy:  float64(cpuBusy) / 1000,
	})
	if err := peer.WriteLine(w, "STATS", strconv.Itoa(len(conts)), string(host)); err != nil {
		return
	}
	for _, c := range conts {
		info := byID[c.ID]
		info.ID = c.ID
		info.Name = strings.TrimPrefix(c.Names, "/")
		info.Image = c.Image
		info.Status = c.Status
		line, err := json.Marshal(info)
		if err != nil {
			continue
		}
		if err := peer.WriteLine(w, string(line)); err != nil {
			return
		}
	}
}

// handleRun executes one job on this connection. The connection stays bound
// to the job until EXIT — streams flow live, signals travel the same pipe.
func (d *daemon) handleRun(r *bufio.Reader, w *bufio.Writer) {
	idTok, err := peer.ReadLine(r)
	if err != nil {
		return
	}
	imgTok, err := peer.ReadLine(r)
	if err != nil {
		return
	}
	jobID := strings.Join(idTok, "")
	image := strings.Join(imgTok, "")
	if jobID == "" || image == "" {
		_ = peer.WriteLine(w, "ERR", "missing jobid or image")
		return
	}

	// header: ENV lines, then CMD, then argv lines until a blank line
	var env []string
	for {
		tok, err := peer.ReadLine(r)
		if err != nil {
			return
		}
		if len(tok) == 0 {
			return // blank line before CMD is a protocol error
		}
		if tok[0] == "ENV" {
			env = append(env, strings.Join(tok[1:], " "))
			continue
		}
		if tok[0] == "CMD" {
			break
		}
		return // unknown header token
	}
	var argv []string
	for {
		tok, err := peer.ReadLine(r)
		if err != nil {
			return
		}
		if len(tok) == 0 {
			break
		}
		argv = append(argv, strings.Join(tok, " "))
	}

	workdir := filepath.Join(d.state, "jobs", jobID)
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		_ = peer.WriteLine(w, "ERR", "workdir: "+err.Error())
		return
	}
	j, err := runner.StartInteractive(runner.InteractiveSpec{ID: jobID, Image: image, Env: env, Workdir: workdir, Argv: argv, Node: d.name})
	if err != nil {
		_ = peer.WriteLine(w, "ERR", err.Error())
		return
	}
	if err := peer.WriteLine(w, "RUNNING", jobID); err != nil {
		_ = j.Kill()
		return
	}

	var wmu sync.Mutex // serialize writers to w (relay goroutines + EXIT)
	relay := func(fd string, src io.Reader) {
		buf := make([]byte, 32*1024)
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				wmu.Lock()
				_ = peer.WriteOutFrame(w, fd, buf[:n])
				wmu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}

	// stdin pump: frames in, container stdin out. A dead connection means a
	// dead client — kill the job, leave no orphans (Rule of Repair).
	go func() {
		for {
			tok, err := peer.ReadLine(r)
			if err != nil {
				_ = j.Kill()
				j.Stdin.Close()
				return
			}
			if len(tok) == 0 {
				continue
			}
			switch tok[0] {
			case "DATA":
				n, err := strconv.Atoi(tok[1])
				if err != nil || n < 0 {
					_ = j.Kill()
					return
				}
				payload := make([]byte, n)
				if _, err := io.ReadFull(r, payload); err != nil {
					_ = j.Kill()
					return
				}
				j.Stdin.Write(payload)
			case "EOF":
				j.Stdin.Close()
				return
			case "SIGNAL":
				if len(tok) > 1 {
					_ = j.Signal(tok[1])
				}
			}
		}
	}()

	var rg sync.WaitGroup
	rg.Add(2)
	go func() {
		defer rg.Done()
		relay("0", j.Stdout)
	}()
	go func() {
		defer rg.Done()
		relay("1", j.Stderr)
	}()

	rg.Wait() // Drain both pipes before exec.Cmd.Wait closes them.
	code := j.Wait()
	wmu.Lock()
	_ = peer.WriteLine(w, "EXIT", strconv.Itoa(code))
	wmu.Unlock()
}
