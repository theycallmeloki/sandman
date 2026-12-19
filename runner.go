// The execution-backend seam:
// job execution goes through the Runner interface. The control plane
// describes the run (image, argv, env, mounts, resources, identity,
// stdin) and the runner executes it; the container backend and a future
// process backend are interchangeable behind it. RunResult classifies
// provisioning failures (the environment could not be produced — a bad
// image, an unavailable runtime — the command never started) separately
// from user-code failures (a non-zero exit). Signal delivery (timeout
// kills, cancel) is in the seam.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"sandman/client"
)

// Runner executes one command per the control plane's description.
type Runner interface {
	// Run executes the spec and returns its outcome.
	Run(spec JobSpec) RunResult
	// Kill terminates a running execution by its stable name (the datum
	// timeout kill, job timeout, cancel). The error is the runtime's (a
	// kill of a not-yet-started execution can be lost; cancel retries).
	Kill(name string) error
}

// JobSpec is everything the control plane passes to the execution backend
// for one run of a command (the fields formerly hard-coded at the
// container-invocation site).
type JobSpec struct {
	// Image is the execution image; empty means the backend's default.
	Image string
	// NodeName is the host identity the run is labelled with.
	NodeName string
	// Name is the run's stable identity (the container name).
	Name string
	Cmd  []string
	// Stdin lines, fed on the run's stdin (empty = no stdin).
	Stdin []string
	// Env is the environment as KEY=VALUE entries.
	Env []string
	// Mounts is the backend's mount vocabulary ("-v" pairs for the
	// container backend; ignored by the process backend).
	Mounts []string
	// OutDir is where the run's /sandman/out maps.
	OutDir string
	// PathMap translates the execution-internal paths the spec's env and
	// workdir reference (/sandman/out, /sandman/in/<side>, /sandman/view/
	// <side>, /tmp) to host paths — the process backend runs the command
	// directly against the staging dirs, with no mounts.
	PathMap map[string]string
	// Capture receives the full combined output (the log store), when set.
	Capture io.Writer
	// Workdir is the working directory inside the execution; empty means
	// the backend default.
	Workdir string
	// User is the identity to run user code as; empty = root.
	User             string
	ResourceLimits   *client.ResourceLimits
	ResourceRequests *client.ResourceRequests
	// Gpus are the device indices (docker/CUDA numbering) this run is
	// allocated by the control plane; empty means no GPU. The container
	// sees exactly these devices — never "all GPUs".
	Gpus []int
	// ResolveImageDigest asks the backend to report the immutable digest
	// of the executed image in RunResult. It is set where the result is
	// the only evidence channel (a remote worker's reply, a long-lived
	// service's exit); a batch job's control plane resolves it once after
	// the datums finish instead of paying an inspect per datum.
	ResolveImageDigest bool
}

// ImageDigester is the optional Runner capability that resolves an image
// reference to the immutable digest the backend executes. A backend with no
// image concept (processRunner) does not implement it, and a failed
// resolution is reported as an error, never as a zero digest.
type ImageDigester interface {
	ImageDigest(image string) (string, error)
}

// RunResult is one execution's outcome.
type RunResult struct {
	// Code is the exit code (0 = success). User-code failures report a
	// non-zero code with ProvisioningErr nil.
	Code int
	// CPUSeconds is measured user+system CPU time when the backend can
	// observe it (process backend); nil is explicit unknown.
	CPUSeconds *float64
	// Tail is the last 2KB of combined output, for failure reporting.
	Tail string
	// ProvisioningErr reports an environment failure — the command never
	// started because the runtime could not produce the execution (bad
	// image, runtime unavailable). The control plane surfaces it as the
	// pipeline's crashed state, never as user-code failure.
	ProvisioningErr error
	// ImageDigest is the immutable OCI digest the backend resolved for the
	// executed image. Empty means the backend could not observe it (no
	// image concept, image never pulled, or no repo digest recorded) and
	// is surfaced as explicit unknown, never fabricated.
	ImageDigest string
}

// isProvisioningError reports whether a failed run never started the
// execution — an environment problem, not a user-code failure.
func isProvisioningError(tail string) bool {
	// A first-run pull that succeeded is NOT a provisioning failure:
	// docker prints "Unable to find image" as an informational notice
	// even when the pull completes, so that marker alone would
	// misclassify a user-code failure that follows a slow first pull as
	// an environment problem — crashing the pipeline (which then stops
	// scheduling) on a perfectly fixable transform. The pull-success
	// markers say the image WAS obtainable; whatever failed after that
	// is not provisioning.
	for _, ok := range []string{"Pull complete", "Downloaded newer image", "Status: Downloaded"} {
		if strings.Contains(tail, ok) {
			return false
		}
	}
	for _, marker := range []string{
		"invalid reference format",
		"Unable to find image",
		"pull access denied",
		"No such image",
		"failed to resolve reference",
		"manifest unknown",
		"image not found",
	} {
		if strings.Contains(tail, marker) {
			return true
		}
	}
	return false
}

// digestFromImageRef returns the digest already pinned in an image
// reference (repo@sha256:...), or "" when the reference is tag-only.
func digestFromImageRef(ref string) string {
	_, digest, ok := strings.Cut(ref, "@")
	if !ok {
		return ""
	}
	if !validImageDigest(digest) {
		return ""
	}
	return digest
}

// validImageDigest accepts the OCI content-digest shape shared by the
// program-run and run-observability contracts: <algorithm>:<32..128 hex>.
func validImageDigest(digest string) bool {
	algorithm, hex, ok := strings.Cut(digest, ":")
	if !ok || algorithm == "" || len(hex) < 32 || len(hex) > 128 {
		return false
	}
	for _, r := range algorithm {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("+._-", r) {
			return false
		}
	}
	for _, r := range hex {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

// imageRepository strips a tag or digest from an image reference, keeping
// a registry host's port intact (the colon after the last slash is the
// tag separator; an earlier one belongs to the host:port).
func imageRepository(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		ref = ref[:colon]
	}
	return ref
}

// chooseRepoDigest selects the immutable digest for an image reference
// from the runtime's RepoDigests list: the entry naming the same
// repository wins, otherwise the first well-formed digest is the
// fallback. A malformed entry is never returned.
func chooseRepoDigest(image string, repoDigests []string) string {
	repo := imageRepository(image)
	fallback := ""
	for _, entry := range repoDigests {
		entryRepo, digest, ok := strings.Cut(entry, "@")
		if !ok || !validImageDigest(digest) {
			continue
		}
		if entryRepo == repo {
			return digest
		}
		if fallback == "" {
			fallback = digest
		}
	}
	return fallback
}

// ImageDigest resolves the immutable repo digest docker holds for image.
// It reads local runtime state only (no registry call, no credential use).
// An image that is not present, has no repo digest, or was built locally
// without one yields an error; callers record that as explicit unknown.
func (containerRunner) ImageDigest(image string) (string, error) {
	if image == "" {
		image = "alpine"
	}
	if digest := digestFromImageRef(image); digest != "" {
		return digest, nil
	}
	// Bounded like the other runtime probes: a stalled docker daemon must
	// not hold a job's settlement (or a service start) open indefinitely.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", image).Output()
	if err != nil {
		return "", fmt.Errorf("inspect image %q: %w", image, err)
	}
	var repoDigests []string
	if err := json.Unmarshal(bytes.TrimSpace(out), &repoDigests); err != nil {
		return "", fmt.Errorf("decode repo digests for %q: %w", image, err)
	}
	digest := chooseRepoDigest(image, repoDigests)
	if digest == "" {
		return "", fmt.Errorf("image %q has no immutable repo digest", image)
	}
	return digest, nil
}

// containerRunner executes runs in throwaway containers (the production
// backend): `docker run --rm` per run, with the pipeline's declared
// resources applied exactly to the environment that executes its jobs.
// The memory request is applied as --memory-reservation and the CPU
// request as an allocation (CPU 0.5 requested as 500m); the memory
// limit becomes --memory and the CPU limit --cpus (CPU 0.5 as a 500m
// limit). The disk/ephemeral-storage request is accepted, recorded, and
// round-tripped by InspectPipeline, but not enforced — the container
// backend has no portable per-container writable-layer quota. When no
// resource limits are declared, no limits are injected at all: absence
// of declared limits never causes an implicit or default limit to be
// applied, even though the pipeline has a parallelism spec. The
// configured user identity and working directory are applied inside the
// environment — the user's code runs as that user (observable via
// whoami) with that working directory (observable via pwd), while
// inputs remain readable at the standard input mount regardless of the
// working directory. Provisioning failures are classified from the
// runtime's error output.
type containerRunner struct{}

// Run executes one command in a throwaway container under an explicit
// name, with the spec's mounts and output directory, and returns the exit
// code plus a tail of combined stderr/stdout for failure reporting.
func (containerRunner) Run(spec JobSpec) RunResult {
	image := spec.Image
	if image == "" {
		image = "alpine"
	}
	args := []string{"run", "--rm", "--name", spec.Name,
		"--label", "sandman.node=" + spec.NodeName,
		"-v", spec.OutDir + ":/sandman/out",
	}
	// resource requests and limits are applied to the execution
	// environment. Sandbox deviation: docker
	// expresses a CPU request only as an allocation, so a CPU request
	// without a limit sets the container's CPU allocation; an
	// ephemeral-storage (disk) request is recorded but not enforceable
	// on docker's default driver.
	if spec.ResourceLimits != nil {
		if spec.ResourceLimits.Memory != "" {
			args = append(args, "--memory", spec.ResourceLimits.Memory)
		}
		if spec.ResourceLimits.CPU > 0 {
			args = append(args, "--cpus", fmt.Sprintf("%g", spec.ResourceLimits.CPU))
		}
	}
	if spec.ResourceRequests != nil {
		if spec.ResourceRequests.Memory != "" {
			args = append(args, "--memory-reservation", spec.ResourceRequests.Memory)
		}
		if spec.ResourceRequests.CPU > 0 && (spec.ResourceLimits == nil || spec.ResourceLimits.CPU == 0) {
			args = append(args, "--cpus", fmt.Sprintf("%g", spec.ResourceRequests.CPU))
		}
	}
	if len(spec.Gpus) > 0 {
		// GPU allocation is explicit per run: docker gets the concrete
		// device indices, so a GPU job sees exactly its own device and
		// never "all GPUs by default".
		devices := make([]string, 0, len(spec.Gpus))
		for _, g := range spec.Gpus {
			devices = append(devices, strconv.Itoa(g))
		}
		args = append(args, "--gpus", "device="+strings.Join(devices, ","))
	} else if spec.ResourceRequests != nil && spec.ResourceRequests.GPU > 0 {
		// a GPU request the placement never satisfied: the environment
		// cannot be produced here (docker needs concrete devices), and it
		// must never silently degrade to "all GPUs"
		return RunResult{ProvisioningErr: fmt.Errorf("gpu requested but no device assigned — place the pipeline on an execution host advertising free GPUs")}
	}
	args = append(args, spec.Mounts...)
	for _, e := range spec.Env {
		args = append(args, "-e", e)
	}
	if len(spec.Stdin) > 0 {
		args = append(args, "-i")
	}
	workdir := spec.Workdir
	if workdir == "" {
		workdir = "/sandman/out"
	}
	args = append(args, "-w", workdir)
	if spec.User != "" {
		// Run user code as the configured identity: create the user and
		// working directory in-container, then su to it. Needs a
		// busybox-style image (alpine): adduser + su are provided.
		inner := "cd " + shQuote(workdir) + " && exec " + joinSh(spec.Cmd)
		script := fmt.Sprintf("adduser -D %s 2>/dev/null; mkdir -p %s; chown -R %s %s 2>/dev/null; chown %s /sandman/out 2>/dev/null; su %s -c %s",
			shQuote(spec.User), shQuote(workdir), shQuote(spec.User), shQuote(workdir), shQuote(spec.User), shQuote(spec.User), shQuote(inner))
		spec.Cmd = []string{"sh", "-c", script}
	}

	cmd := exec.Command("docker", append(append(args, image), spec.Cmd...)...)
	if len(spec.Stdin) > 0 {
		cmd.Stdin = strings.NewReader(strings.Join(spec.Stdin, "\n") + "\n")
	}
	var buf bytes.Buffer
	w := io.Writer(&buf)
	if spec.Capture != nil {
		w = io.MultiWriter(&buf, spec.Capture)
	}
	cmd.Stdout = w
	cmd.Stderr = w
	res := RunResult{}
	if runErr := cmd.Run(); runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			res.Code = ee.ExitCode()
		} else {
			res.Code = 1
		}
	}
	res.Tail = buf.String()
	if len(res.Tail) > 2000 {
		res.Tail = res.Tail[len(res.Tail)-2000:]
	}
	if res.Code != 0 && isProvisioningError(res.Tail) {
		res.ProvisioningErr = fmt.Errorf("%s", strings.TrimSpace(res.Tail))
	}
	// The image is local after the run (the pull happens inside docker
	// run), so the digest resolved here is the immutable content the
	// execution used. A failure to resolve leaves it empty — explicit
	// unknown, never a fabricated digest. Only callers that consume the
	// result as evidence ask for the extra inspect.
	if spec.ResolveImageDigest {
		if digest, err := (containerRunner{}).ImageDigest(image); err == nil {
			res.ImageDigest = digest
		}
	}
	return res
}

// Kill force-kills a running container by name.
func (containerRunner) Kill(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "docker", "kill", name).Run()
}

// processRunner executes runs as local processes: the command runs
// against the staging directories directly,
// with the execution-internal paths translated via the spec's PathMap. No
// container runtime, no images, millisecond-scale. Documented policy
// differences from the container backend: resource requests/limits
// are not enforced (accept-and-record), the configured user
// identity is not applied (the process runs as the daemon's user), and
// provisioning never fails — there is no image to obtain, so the crashed
// state is unreachable here.
//
// Environment isolation: unlike the daemon's own subprocesses, a job does
// NOT inherit the daemon's full environment. It receives only an explicit
// allowlist of runtime variables (PATH, HOME, TMPDIR, LANG, LC_*, TZ,
// DOCKER_HOST, …; see processRunnerEnvAllowlist) plus its own declared
// env, so daemon-only secrets such as SANDMAN_AUTH_PASSWORD or cloud
// credentials never reach user code.
type processRunner struct {
	// mu guards reg: the backend's live-process registry, created on first
	// use so the zero value (and a directly constructed test backend) is
	// ready.
	mu  sync.Mutex
	reg *procRegistry
}

// procRegistry is the process backend's live-process registry (name →
// command). It is owned by one processRunner: Kill terminates a run in
// flight (datum timeout, job timeout, cancel) through it, and no other
// runner observes those executions.
type procRegistry struct {
	mu    sync.Mutex
	procs map[string]*exec.Cmd
	seq   int
}

// registry returns the backend's process registry, creating it on first
// use.
func (r *processRunner) registry() *procRegistry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reg == nil {
		r.reg = &procRegistry{procs: map[string]*exec.Cmd{}}
	}
	return r.reg
}

// add registers a started command under its stable name (or a generated
// one) and returns the name it used.
func (p *procRegistry) add(name string, cmd *exec.Cmd) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.procs == nil {
		p.procs = map[string]*exec.Cmd{}
	}
	p.seq++
	if name == "" {
		name = fmt.Sprintf("proc-%d", p.seq)
	}
	p.procs[name] = cmd
	return name
}

// remove drops a finished command's registry entry.
func (p *procRegistry) remove(name string) {
	p.mu.Lock()
	delete(p.procs, name)
	p.mu.Unlock()
}

// get returns a running command by its stable name.
func (p *procRegistry) get(name string) (*exec.Cmd, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cmd, ok := p.procs[name]
	return cmd, ok
}

// processRunnerEnvAllowlist is the explicit set of daemon environment
// variables a process-run job inherits. The process backend must not hand
// user code the daemon's whole environment: that environment may carry
// API credentials (SANDMAN_AUTH_*), cloud keys, or any other secret the
// operator exported. Only ordinary runtime plumbing crosses the boundary,
// plus the job's own explicit env (transform env, secret bindings, and
// job metadata), which always wins on a key collision.
var processRunnerEnvAllowlist = map[string]bool{
	"PATH":              true, // find sh, python, … as the daemon would
	"HOME":              true, // tool caches and dotfiles
	"TMPDIR":            true, // scratch location
	"TMP":               true,
	"TEMP":              true,
	"LANG":              true, // locale / encoding
	"LANGUAGE":          true,
	"TZ":                true, // timestamps
	"DOCKER_HOST":       true, // docker client configuration, when used
	"DOCKER_TLS_VERIFY": true,
	"DOCKER_CERT_PATH":  true,
	"USER":              true, // identity-aware tools
	"LOGNAME":           true,
	"SHELL":             true,
}

// processRunnerEnvAllowed reports whether key may be inherited: the fixed
// allowlist above, or the LC_* locale family.
func processRunnerEnvAllowed(key string) bool {
	return processRunnerEnvAllowlist[key] || strings.HasPrefix(key, "LC_")
}

// processRunnerEnv builds the environment for one process-run job: the
// allowlisted daemon variables first, then the job's explicit entries
// (which override on a duplicate key). The result is sorted for stable
// behavior and deduplicated — execve must never see two values for one
// key, where which value wins would depend on the runtime's getenv.
func processRunnerEnv(jobEnv []string) []string {
	vals := make(map[string]string, len(jobEnv))
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !processRunnerEnvAllowed(k) {
			continue
		}
		vals[k] = v
	}
	for _, kv := range jobEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		vals[k] = v
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+vals[k])
	}
	return out
}

// Run executes the command as a local process: env and workdir translated
// through PathMap, output captured (log store + tail), exit code mapped
// 1:1. The command's working directory is created if missing.
func (r *processRunner) Run(spec JobSpec) RunResult {
	// env values and the workdir translate through the /sandman/
	// execution namespace only: an already-host value (the staging dirs
	// live under /tmp) must never be re-translated through the /tmp key
	translatePath := func(p string) string {
		for container, host := range spec.PathMap {
			if !strings.HasPrefix(container, "/sandman/") {
				continue
			}
			if p == container {
				return host
			}
			if strings.HasPrefix(p, container+"/") {
				return host + p[len(container):]
			}
		}
		return p
	}
	// the command text may reference the execution-internal paths
	// literally, embedded anywhere in the string (transforms hard-code
	// /sandman/view/<side>/... or /tmp/... inside a script): replace
	// every occurrence with its host staging directory. /tmp is replaced
	// FIRST — the /sandman/ translations emit host paths under the state
	// dir (a /tmp/... prefix), which a later /tmp pass would mangle; the
	// /tmp pass output, by contrast, never contains a /sandman/ key.
	translateText := func(s string) string {
		for container, host := range spec.PathMap {
			if container == "/tmp" {
				s = strings.ReplaceAll(s, container, host)
			}
		}
		for container, host := range spec.PathMap {
			if container == "/tmp" || !strings.HasPrefix(container, "/sandman/") {
				continue
			}
			s = strings.ReplaceAll(s, container, host)
		}
		return s
	}
	env := make([]string, 0, len(spec.Env)+1)
	for _, e := range spec.Env {
		if k, v, ok := strings.Cut(e, "="); ok && strings.HasPrefix(v, "/sandman/") {
			env = append(env, k+"="+translatePath(v))
			continue
		}
		env = append(env, e)
	}
	workdir := spec.Workdir
	if workdir == "" {
		workdir = "/sandman/out"
	}
	workdir = translatePath(workdir)
	os.MkdirAll(workdir, 0o755)

	cmdArgs := make([]string, len(spec.Cmd))
	for i, a := range spec.Cmd {
		cmdArgs[i] = translateText(a)
	}
	if os.Getenv("SANDMAN_DEBUG_RUNNER") != "" {
		fmt.Fprintf(os.Stderr, "DEBUG runner: name=%s env=%v cmd=%v dir=%s pathmap=%v\n", spec.Name, env, cmdArgs, workdir, spec.PathMap)
	}
	cmd := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	cmd.Env = processRunnerEnv(env)
	cmd.Dir = workdir
	if len(spec.Stdin) > 0 {
		cmd.Stdin = strings.NewReader(strings.Join(spec.Stdin, "\n") + "\n")
	}
	var buf bytes.Buffer
	w := io.Writer(&buf)
	if spec.Capture != nil {
		w = io.MultiWriter(&buf, spec.Capture)
	}
	cmd.Stdout = w
	cmd.Stderr = w
	// the process runs in its own group so a kill terminates the whole
	// tree: sh -c forks children (sleep etc.) that inherit the output
	// pipes — killing only the shell would leave the pipes open and
	// cmd.Wait would block on their EOF forever
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		// the command itself could not start (missing interpreter):
		// a provisioning-class failure
		return RunResult{Code: 1, Tail: err.Error(), ProvisioningErr: err}
	}
	reg := r.registry()
	procName := reg.add(spec.Name, cmd)
	runErr := cmd.Wait()
	reg.remove(procName)
	res := RunResult{}
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			res.Code = ee.ExitCode()
		} else {
			res.Code = 1
		}
	}
	res.Tail = buf.String()
	if len(res.Tail) > 2000 {
		res.Tail = res.Tail[len(res.Tail)-2000:]
	}
	if cmd.ProcessState != nil {
		cpu := (cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()).Seconds()
		res.CPUSeconds = &cpu
	}
	return res
}

// Kill terminates a running process by its stable name.
func (r *processRunner) Kill(name string) error {
	cmd, ok := r.registry().get(name)
	if os.Getenv("SANDMAN_DEBUG_RUNNER") != "" {
		fmt.Fprintf(os.Stderr, "DEBUG kill: name=%s found=%v\n", name, ok)
	}
	if !ok {
		return fmt.Errorf("no process named %q", name)
	}
	// kill the whole process group (negative pid): the shell's children
	// must die too, or the inherited output pipes keep Wait blocked
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
