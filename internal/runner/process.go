package runner

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
)

// Process executes runs as local processes: the command runs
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
type Process struct {
	// mu guards reg: the backend's live-process registry, created on first
	// use so the zero value (and a directly constructed test backend) is
	// ready.
	mu  sync.Mutex
	reg *procRegistry
}

// procRegistry is the process backend's live-process registry (name →
// command). It is owned by one Process: Kill terminates a run in
// flight (datum timeout, job timeout, cancel) through it, and no other
// runner observes those executions.
type procRegistry struct {
	mu    sync.Mutex
	procs map[string]*exec.Cmd
	seq   int
}

// registry returns the backend's process registry, creating it on first
// use.
func (r *Process) registry() *procRegistry {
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
func (r *Process) Run(spec JobSpec) RunResult {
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
func (r *Process) Kill(name string) error {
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
