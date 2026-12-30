// Package worker executes remote datum attempts and manages worker services.
package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sandman/client"
	cachepkg "sandman/internal/cache"
	"sandman/internal/execution"
	"sandman/internal/runner"
	"sandman/internal/store"
)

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

// Executor runs shipped datum attempts on one execution host.
type Executor struct {
	Name       string
	Cache      *cachepkg.Cache
	Downloader *Downloader
	Tracker    *Tracker
}

// ServeHTTP handles an authenticated POST /exec. Draining rejections precede decoding.
func (e Executor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tracker := e.Tracker
	if tracker != nil && !tracker.CanAccept() {
		tracker.WriteDraining(w)
		return
	}
	var req execution.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if tracker != nil {
		if !tracker.begin(req.Cname) {
			tracker.WriteDraining(w)
			return
		}
		defer tracker.done(req.Cname)
	}
	if req.Stream {
		e.stream(w, r, req)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(e.Run(r.Context(), req, nil))
}

// stream sends live NDJSON output followed by the final result.
func (e Executor) stream(w http.ResponseWriter, r *http.Request, req execution.ExecRequest) {
	w.Header().Set("Content-Type", execution.StreamType)
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	var mu sync.Mutex
	enc := json.NewEncoder(w)
	write := func(ev execution.ExecStreamEvent) error {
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
		if err := write(execution.ExecStreamEvent{Type: "out", Data: p}); err != nil {
			return 0, err
		}
		return len(p), nil
	})
	res := e.Run(r.Context(), req, live)
	_ = write(execution.ExecStreamEvent{Type: "result", Result: &res})
}

// writerFunc adapts a function to io.Writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Run materializes the inputs, runs the primary and optional recovery
// commands and collects outputs. A nil live writer disables streaming.
func (e Executor) Run(ctx context.Context, req execution.ExecRequest, live io.Writer) execution.ExecResult {
	nodeName := e.Name
	dir, err := os.MkdirTemp("", "sandman-worker-*")
	if err != nil {
		return execution.ExecResult{Error: err.Error()}
	}
	defer os.RemoveAll(dir)
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return execution.ExecResult{Error: err.Error()}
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
			return execution.ExecResult{Error: err.Error()}
		}
		for _, f := range sd.Files {
			dst := filepath.Join(inDir, filepath.FromSlash(f.Path))
			missing, merr := MaterializeFile(dst, f, InputOptions{
				Context:  ctx,
				Cache:    e.Cache,
				Fetcher:  e.Downloader,
				NodeName: nodeName,
			})
			if merr != nil {
				return execution.ExecResult{Error: merr.Error()}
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
		return execution.ExecResult{Error: "worker input cache miss", MissingInputs: missingInputs}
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
				return execution.ExecResult{TimedOut: true, JobDeadlineExpired: true, Error: "job deadline exceeded"}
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
				if c := runner.CopyDir(filepath.Join(dir, "in", sd.Name), outDir); c != 0 {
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
		var outputs []execution.ShipFile
		if err := store.WalkFiles(outDir, link, func(rel string, data []byte) error {
			outputs = append(outputs, execution.ShipFile{Path: rel, Data: data})
			return nil
		}); err != nil {
			return execution.ExecResult{PrimaryCode: primaryCode, ErrCode: errCode, Tail: tail, TimedOut: timedOut.Load(), JobDeadlineExpired: jobDeadlineExpired.Load(), ImageDigest: imageDigest, Error: "scan output: " + err.Error(), Log: shippedLog(logBuf.String()), CPUSeconds: cpu}
		}
		if len(tail) > 2000 {
			tail = tail[len(tail)-2000:]
		}
		return execution.ExecResult{PrimaryCode: primaryCode, ErrCode: errCode, Tail: tail, TimedOut: timedOut.Load(), JobDeadlineExpired: jobDeadlineExpired.Load(), ImageDigest: imageDigest, Outputs: outputs, Log: shippedLog(logBuf.String()), CPUSeconds: cpu}
	}
	if len(tail) > 2000 {
		tail = tail[len(tail)-2000:]
	}
	return execution.ExecResult{PrimaryCode: primaryCode, ErrCode: errCode, Tail: tail, TimedOut: timedOut.Load(), JobDeadlineExpired: jobDeadlineExpired.Load(), ImageDigest: imageDigest, Log: shippedLog(logBuf.String()), CPUSeconds: cpu}
}

// runDatumContainer runs one command through the container backend — the
// remote execution host's worker executor: nodeName is the host
// identity the container is labelled with; gpus are the device indices
// the control plane allocated for this attempt (empty = no GPU). The
// resolved image digest travels back with the result so the control plane
// can record what the worker executed.
func runDatumContainer(tr *client.Transform, nodeName, cname string, env []string, mounts []string, outDir string, capture io.Writer, argv, stdin []string, gpus []int) (int, string, string, *float64) {
	spec := runner.DatumSpec(tr, nodeName, cname, env, mounts, outDir, capture, argv, stdin, gpus)
	spec.ResolveImageDigest = true // the worker's reply is the only evidence channel
	res := runner.Container{}.Run(spec)
	return res.Code, res.Tail, res.ImageDigest, res.CPUSeconds
}
