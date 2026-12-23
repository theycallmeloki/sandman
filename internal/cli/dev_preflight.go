package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"sandman/internal/project"
	"sandman/internal/templates"
)

const (
	devDefaultPort = 14242
	devContextAPI  = "sandman.contexts/v1"
	devContextKind = "Contexts"
)

// devError carries the JSON error code and exit code for a dev failure.
type devError struct {
	code     string
	exitCode int
	err      error
	report   *project.Report
	file     string
}

func (e *devError) Error() string {
	if e.err == nil {
		return e.code
	}
	return e.err.Error()
}

func (e *devError) Unwrap() error { return e.err }

func devValErr(err error) *devError {
	return &devError{code: ErrorCodeValidation, exitCode: 1, err: err}
}

func devOpErr(err error) *devError {
	return &devError{code: ErrorCodeOperation, exitCode: 1, err: err}
}

// devPreflight is the resolved, validated state before any child process
// starts.
type devPreflight struct {
	root            string
	rootReal        string
	projectFile     string
	project         *project.Project
	manifest        *templates.Manifest
	devDir          string
	stateDir        string
	logsDir         string
	runDir          string
	watchDir        string
	cacheDir        string
	bootstrapPath   string
	daemonLog       string
	workerLog       string
	devLog          string
	lockPath        string
	sessionPath     string
	daemonPort      int
	workerPort      int
	runner          string
	requiresWorker  bool
	workerLabels    []string
	primaryPipeline string
	contextPort     int
	warning         string
}

// Deterministic Docker dev preflight failure classes. Each class has a
// distinct diagnostic and remediation so preflight failures do not collapse
// into one opaque "docker version failed" error.
const (
	devDiagDockerCLIMissing          = "docker_cli_missing"
	devDiagDockerDaemonUnreachable   = "docker_daemon_unreachable"
	devDiagDockerSocketPermission    = "docker_socket_permission_denied"
	devDiagDockerImageMissing        = "docker_image_missing"
	devDiagDockerRegistryUnavailable = "docker_registry_unavailable"
	devDiagPortInUse                 = "port_in_use"
	devDiagPlacementUnavailable      = "placement_unavailable"
)

// devPrerequisiteDiagnostic is a classified dev preflight failure with a
// concise sanitized underlying root cause and deterministic remediation.
type devPrerequisiteDiagnostic struct {
	Class       string
	Summary     string
	RootCause   string
	Remediation string
}

func (d *devPrerequisiteDiagnostic) Error() string { return d.String() }

func (d *devPrerequisiteDiagnostic) String() string {
	if d == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "class=%s", d.Class)
	if d.Summary != "" {
		fmt.Fprintf(&b, ": %s", d.Summary)
	}
	if d.RootCause != "" {
		fmt.Fprintf(&b, "; root cause: %s", d.RootCause)
	}
	if d.Remediation != "" {
		fmt.Fprintf(&b, "; remediation: %s", d.Remediation)
	}
	return b.String()
}

// Test seams for preflight checks.
var (
	devDockerLookPath    = exec.LookPath
	devDockerCommand     = runDevDockerCommand
	devDockerCheck       = devCheckDockerRuntime
	devDockerImageCheck  = devCheckDockerImage
	devPlacementCheck    = devCheckDevPlacement
	devAvailableGPUCount = detectLocalGPUCount
	devLookupContextPort = readDevContextPort
)

func runDevDockerCommand(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return string(out), err
}

func devCheckDockerRuntime() error {
	if _, err := devDockerLookPath("docker"); err != nil {
		return &devPrerequisiteDiagnostic{
			Class:       devDiagDockerCLIMissing,
			Summary:     "docker CLI not found on PATH",
			RootCause:   devSanitizeDockerRootCause(err.Error(), nil),
			Remediation: "install Docker and ensure the `docker` command is available on PATH, then re-run `sandman dev --once`",
		}
	}
	out, err := devDockerCommand(10*time.Second, "version")
	if err == nil {
		return nil
	}
	class, summary, matched := devMatchDockerRuntimeFailure(out, err)
	if !matched {
		class = devDiagDockerDaemonUnreachable
		summary = "container runtime unavailable: docker version failed"
	}
	return &devPrerequisiteDiagnostic{
		Class:       class,
		Summary:     summary,
		RootCause:   devSanitizeDockerRootCause(out, err),
		Remediation: devDockerRuntimeRemediation(class),
	}
}

func devMatchDockerRuntimeFailure(output string, err error) (class, summary string, matched bool) {
	lower := strings.ToLower(output + "\n" + devErrorText(err))
	for _, marker := range []string{
		"permission denied while trying to connect",
		"got permission denied",
		"docker daemon socket",
		"connect: permission denied",
		"docker.sock: permission denied",
	} {
		if strings.Contains(lower, marker) {
			return devDiagDockerSocketPermission, "container runtime unavailable: docker socket permission denied", true
		}
	}
	for _, marker := range []string{
		"cannot connect to the docker daemon",
		"is the docker daemon running",
		"error during connect",
		"failed to connect to the docker api",
		"docker daemon is not running",
		"unable to resolve docker host",
		"connection refused",
		"connection reset by peer",
		"dial unix",
		"docker.sock",
		"context deadline exceeded",
		"client.timeout exceeded",
		"i/o timeout",
		"connect: no such file or directory",
	} {
		if strings.Contains(lower, marker) {
			return devDiagDockerDaemonUnreachable, "container runtime unavailable: docker version failed", true
		}
	}
	if strings.Contains(lower, "executable file not found") || errors.Is(err, exec.ErrNotFound) {
		return devDiagDockerCLIMissing, "docker CLI not found on PATH", true
	}
	return "", "", false
}

func devDockerRuntimeRemediation(class string) string {
	switch class {
	case devDiagDockerCLIMissing:
		return "install Docker and ensure the `docker` command is available on PATH, then re-run `sandman dev --once`"
	case devDiagDockerSocketPermission:
		return "grant the current user access to the Docker socket (for example add the user to the `docker` group and re-login, or use a Docker context the user can access), then re-run `sandman dev --once`"
	default:
		return "start the Docker daemon (`docker version` must succeed), then re-run `sandman dev --once`"
	}
}

func devCheckDockerImage(image string) error {
	image = strings.TrimSpace(image)
	if image == "" {
		return nil
	}
	inspectOut, inspectErr := devDockerCommand(15*time.Second, "image", "inspect", "--format", "{{.Id}}", image)
	if inspectErr == nil {
		return nil
	}
	if class, summary, matched := devMatchDockerRuntimeFailure(inspectOut, inspectErr); matched {
		return &devPrerequisiteDiagnostic{
			Class:       class,
			Summary:     summary,
			RootCause:   devSanitizeDockerRootCause(inspectOut, inspectErr),
			Remediation: devDockerRuntimeRemediation(class),
		}
	}
	// The image is not local. Check whether the registry can provide it so a
	// missing offline image is distinguished from a registry failure.
	manifestOut, manifestErr := devDockerCommand(10*time.Second, "manifest", "inspect", image)
	if manifestErr == nil {
		return nil
	}
	if class, summary, matched := devMatchDockerRuntimeFailure(manifestOut, manifestErr); matched {
		return &devPrerequisiteDiagnostic{
			Class:       class,
			Summary:     summary,
			RootCause:   devSanitizeDockerRootCause(manifestOut, manifestErr),
			Remediation: devDockerRuntimeRemediation(class),
		}
	}
	root := devSanitizeDockerRootCause(manifestOut, manifestErr)
	if root == "" {
		root = devSanitizeDockerRootCause(inspectOut, inspectErr)
	}
	if devRegistryFailureIsOffline(manifestOut, manifestErr) {
		return &devPrerequisiteDiagnostic{
			Class:       devDiagDockerImageMissing,
			Summary:     fmt.Sprintf("docker image %s is not available locally and the registry is unreachable", image),
			RootCause:   root,
			Remediation: fmt.Sprintf("pull %s while online (`docker pull %s`) or load it from an archive (`docker load`), then re-run `sandman dev --once`", image, image),
		}
	}
	return &devPrerequisiteDiagnostic{
		Class:       devDiagDockerRegistryUnavailable,
		Summary:     fmt.Sprintf("docker registry unavailable while checking image %s", image),
		RootCause:   root,
		Remediation: fmt.Sprintf("check registry network access, credentials, and that %s exists, or pre-pull %s on the Docker host, then re-run `sandman dev --once`", image, image),
	}
}

func devRegistryFailureIsOffline(output string, err error) bool {
	lower := strings.ToLower(output + "\n" + devErrorText(err))
	for _, marker := range []string{
		"no such host",
		"temporary failure in name resolution",
		"server misbehaving",
		"network is unreachable",
		"no route to host",
		"connection refused",
		"dial tcp",
		"lookup ",
		"proxyconnect tcp",
		"i/o timeout",
		"context deadline exceeded",
		"client.timeout exceeded",
		"tls handshake timeout",
		"connection reset by peer",
		"unexpected eof",
		"offline",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func devCheckDevPlacement(p *project.Project) error {
	gpu := devPlacementGPURequirement(p)
	if gpu <= 0 {
		return nil
	}
	have := devAvailableGPUCount()
	if have >= gpu {
		return nil
	}
	return &devPrerequisiteDiagnostic{
		Class:       devDiagPlacementUnavailable,
		Summary:     "no compatible local placement worker",
		RootCause:   fmt.Sprintf("detected %d GPU device(s) on the local host; pipeline placement requires %d", have, gpu),
		Remediation: fmt.Sprintf("run on a host with at least %d available GPU device(s) (nvidia-smi must report them) or remove the GPU request from sandman.yaml, then re-run `sandman dev --once`", gpu),
	}
}

func devPlacementGPURequirement(p *project.Project) int {
	if p == nil {
		return 0
	}
	profiles := map[string]int{}
	for _, r := range p.Resources {
		if r.Requests != nil && r.Requests.GPU != nil && *r.Requests.GPU > 0 {
			profiles[r.Name] = *r.Requests.GPU
		}
	}
	maxGPU := 0
	for _, pl := range p.Pipelines {
		if pl.Resources == "" {
			continue
		}
		if gpu := profiles[pl.Resources]; gpu > maxGPU {
			maxGPU = gpu
		}
	}
	return maxGPU
}

func detectLocalGPUCount() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=index", "--format=csv,noheader").Output()
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func devErrorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

const devRootCauseMaxRunes = 360

var (
	devDockerFlagSecretRE  = regexp.MustCompile(`(?i)(--(?:password|passwd|token|secret|secret-key|access-key|auth|identity-token|api-key)(?:=|\s+))("[^"]*"|'[^']*'|\S+)`)
	devDockerURLUserInfoRE = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s:@]+:[^/\s@]+@`)
	devDockerJSONAuthRE    = regexp.MustCompile(`(?i)("auth"\s*:\s*)"[^"]*"`)
	devDockerEnvSecretRE   = regexp.MustCompile(`(?i)\b((?:DOCKER_)?(?:PASSWORD|PASSWD|TOKEN|SECRET(?:_KEY)?|API_KEY|APIKEY|ACCESS_KEY|PRIVATE_KEY|CREDENTIAL|AUTH_CONFIG|AUTH)\s*=\s*)("[^"]*"|'[^']*'|[^\s;]+)`)
)

// devSanitizeDockerRootCause keeps the useful server/connection lines from
// combined Docker output, removes routine client/version noise, redacts
// credentials, and bounds the result to a concise single line.
func devSanitizeDockerRootCause(output string, err error) string {
	var raw []string
	for _, line := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(output, "\r\n", "\n"), "\r", "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			raw = append(raw, line)
		}
	}
	if len(raw) == 0 && err != nil {
		if text := strings.TrimSpace(err.Error()); text != "" {
			raw = append(raw, text)
		}
	}
	if len(raw) == 0 {
		return ""
	}
	cleaned := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, line := range raw {
		norm := strings.Join(strings.Fields(line), " ")
		if norm == "" || devDockerNoiseLine(strings.ToLower(norm)) || seen[norm] {
			continue
		}
		seen[norm] = true
		cleaned = append(cleaned, norm)
	}
	if len(cleaned) == 0 {
		if err != nil {
			if text := strings.Join(strings.Fields(err.Error()), " "); text != "" {
				cleaned = append(cleaned, text)
			}
		}
		if len(cleaned) == 0 {
			cleaned = append(cleaned, strings.Join(strings.Fields(raw[len(raw)-1]), " "))
		}
	}
	if len(cleaned) > 4 {
		cleaned = cleaned[len(cleaned)-4:]
	}
	for {
		s := devRedactDockerSecrets(strings.Join(cleaned, " | "))
		s = strings.Join(strings.Fields(s), " ")
		if len([]rune(s)) <= devRootCauseMaxRunes || len(cleaned) <= 1 {
			return devTruncateRunes(s, devRootCauseMaxRunes)
		}
		// Prefer keeping the trailing server/connection error over earlier
		// diagnostic detail when the combined cause exceeds the bound.
		cleaned = cleaned[1:]
	}
}

func devDockerNoiseLine(lower string) bool {
	if lower == "client:" || lower == "server:" || strings.HasPrefix(lower, "exit status ") {
		return true
	}
	for _, prefix := range []string{
		"client:", "version:", "api version:", "go version:", "git commit:",
		"built:", "os/arch:", "context:", "experimental:", "docker root dir:",
		"debug mode (client):", "debug mode (server):", "plugins:",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func devRedactDockerSecrets(s string) string {
	s = devDockerURLUserInfoRE.ReplaceAllString(s, "${1}[REDACTED]@")
	s = devDockerJSONAuthRE.ReplaceAllString(s, `${1}"[REDACTED]"`)
	s = devDockerFlagSecretRE.ReplaceAllString(s, "${1}[REDACTED]")
	s = devDockerEnvSecretRE.ReplaceAllString(s, "${1}[REDACTED]")
	return redactText(s)
}

func devTruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

func devAsPrerequisiteDiagnostic(err error) *devPrerequisiteDiagnostic {
	if err == nil {
		return &devPrerequisiteDiagnostic{}
	}
	var diag *devPrerequisiteDiagnostic
	if errors.As(err, &diag) && diag != nil {
		out := *diag
		out.RootCause = devRedactDockerSecrets(strings.Join(strings.Fields(out.RootCause), " "))
		return &out
	}
	return &devPrerequisiteDiagnostic{
		Class:       devDiagDockerDaemonUnreachable,
		Summary:     "container runtime unavailable: docker version failed",
		RootCause:   devSanitizeDockerRootCause("", err),
		Remediation: devDockerRuntimeRemediation(devDiagDockerDaemonUnreachable),
	}
}

func devWorkerPrerequisiteError(err error, labels, images []string, daemonSuffix bool) *devError {
	diag := devAsPrerequisiteDiagnostic(err)
	reason := "GPU request"
	if len(labels) > 0 {
		reason = "placement labels=" + strings.Join(labels, ",")
	}
	details := "docker is required for placed pipelines (" + reason + ")"
	if len(images) > 0 {
		details += "; images=" + strings.Join(images, ",")
	}
	suffix := "ensure the image(s) are present or pullable, then re-run `sandman dev --once`"
	if daemonSuffix {
		suffix = "start the Docker daemon (`docker version` must succeed), " + suffix
	}
	if diag.Class == devDiagPlacementUnavailable {
		suffix = "fix the placement requirement, then re-run `sandman dev --once`"
	}
	return devOpErr(fmt.Errorf("prerequisite failed: %s: %s; %s", details, diag.String(), suffix))
}

func devPreflightRun(opts DevOptions) (*devPreflight, *devError) {
	file := opts.File
	if file == "" {
		file = "./sandman.yaml"
	}
	fileAbs, err := filepath.Abs(file)
	if err != nil {
		return nil, devValErr(fmt.Errorf("resolve project file: %w", err))
	}
	p, rep := project.ParseFile(file)
	if !rep.Valid {
		return nil, &devError{
			code:     ErrorCodeValidation,
			exitCode: 1,
			err:      fmt.Errorf("%w: %s: %d error(s)", project.ErrInvalid, file, len(rep.Diagnostics)),
			report:   rep,
			file:     file,
		}
	}
	root := filepath.Dir(fileAbs)
	rootReal := root
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		rootReal = resolved
	}

	if err := devCheckSandbox(root, rootReal); err != nil {
		return nil, devValErr(err)
	}

	var manifest *templates.Manifest
	manifestPath := filepath.Join(root, ".sandman", "template.json")
	if data, err := os.ReadFile(manifestPath); err == nil {
		m, perr := templates.ParseManifest(data)
		if perr != nil {
			return nil, devValErr(fmt.Errorf("%s: %w", manifestPath, perr))
		}
		if m.Project != p.Name {
			return nil, devValErr(fmt.Errorf("%s: template project %q does not match project definition name %q", manifestPath, m.Project, p.Name))
		}
		for _, sd := range m.SampleData {
			dirAbs := filepath.Join(root, filepath.FromSlash(sd.Dir))
			info, serr := os.Stat(dirAbs)
			if serr != nil || !info.IsDir() {
				return nil, devValErr(fmt.Errorf("sample data directory %q is missing or not a directory", sd.Dir))
			}
			prefix := sd.Dir + "/"
			var samplePaths []string
			for rel, f := range m.Files {
				if f.Role == templates.RoleSeeded && strings.HasPrefix(rel, prefix) {
					samplePaths = append(samplePaths, rel)
				}
			}
			sort.Strings(samplePaths)
			for _, rel := range samplePaths {
				fi, ferr := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
				if ferr != nil || fi.IsDir() {
					return nil, devValErr(fmt.Errorf("sample data file %q is missing", rel))
				}
			}
		}
		manifest = m
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, devValErr(fmt.Errorf("read template manifest %s: %w", manifestPath, err))
	}

	primary := ""
	if manifest != nil {
		primary = manifest.PrimaryPipeline
		if !projectHasPipeline(p, primary) {
			return nil, devValErr(fmt.Errorf("template manifest primaryPipeline %q is not declared in %s", primary, file))
		}
	} else if len(p.Pipelines) > 0 {
		primary = p.Pipelines[0].Name
	}
	if primary == "" {
		return nil, devValErr(fmt.Errorf("%s declares no pipeline and no primary pipeline", file))
	}

	requiresWorker, labels := devWorkerRequirements(p)
	if requiresWorker {
		images := devProjectImageRefs(p)
		if err := devDockerCheck(); err != nil {
			return nil, devWorkerPrerequisiteError(err, labels, images, true)
		}
		if err := devPlacementCheck(p); err != nil {
			return nil, devWorkerPrerequisiteError(err, labels, images, false)
		}
		for _, image := range images {
			if err := devDockerImageCheck(image); err != nil {
				return nil, devWorkerPrerequisiteError(err, labels, images, false)
			}
		}
	}

	ctxPort, _ := devLookupContextPort(root)
	port := devDefaultPort
	if ctxPort > 0 {
		port = ctxPort
	}
	if opts.PortSet {
		if opts.Port == 0 {
			ephemeral, err := devEphemeralPort()
			if err != nil {
				return nil, devOpErr(fmt.Errorf("select ephemeral loopback port: %w", err))
			}
			port = ephemeral
		} else {
			port = opts.Port
		}
	}
	if !opts.PortSet || opts.Port != 0 {
		if err := devPortFree(port); err != nil {
			diag := &devPrerequisiteDiagnostic{
				Class:       devDiagPortInUse,
				Summary:     "port is already in use on 127.0.0.1",
				RootCause:   devSanitizeDockerRootCause(err.Error(), nil),
				Remediation: fmt.Sprintf("choose another with --port N or --port 0 for an ephemeral port (current daemon port %d)", port),
			}
			return nil, devOpErr(fmt.Errorf("daemon port %d on 127.0.0.1 is unavailable: %s; choose another with --port", port, diag.String()))
		}
	}
	workerPort := opts.WorkerPort
	if workerPort != 0 {
		if err := devPortFree(workerPort); err != nil {
			diag := &devPrerequisiteDiagnostic{
				Class:       devDiagPortInUse,
				Summary:     "port is already in use on 127.0.0.1",
				RootCause:   devSanitizeDockerRootCause(err.Error(), nil),
				Remediation: fmt.Sprintf("choose another with --worker-port N or --worker-port 0 for an ephemeral port (current worker port %d)", workerPort),
			}
			return nil, devOpErr(fmt.Errorf("worker port %d on 127.0.0.1 is unavailable: %s; choose another with --worker-port", workerPort, diag.String()))
		}
	}

	warning := ""
	if ctxPort > 0 && port != ctxPort {
		warning = fmt.Sprintf("dev uses port %d but .sandman/contexts.yaml dev context points to 127.0.0.1:%d; --context dev clients must use 127.0.0.1:%d or the context file must be edited", port, ctxPort, port)
	}

	devDir := filepath.Join(root, ".sandman", "dev")
	return &devPreflight{
		root:            root,
		rootReal:        rootReal,
		projectFile:     fileAbs,
		project:         p,
		manifest:        manifest,
		devDir:          devDir,
		stateDir:        filepath.Join(devDir, "state"),
		logsDir:         filepath.Join(devDir, "logs"),
		runDir:          filepath.Join(devDir, "run"),
		watchDir:        filepath.Join(devDir, "watch"),
		cacheDir:        filepath.Join(devDir, "cache"),
		bootstrapPath:   filepath.Join(devDir, "bootstrap.json"),
		daemonLog:       filepath.Join(devDir, "logs", "daemon.log"),
		workerLog:       filepath.Join(devDir, "logs", "worker.log"),
		devLog:          filepath.Join(devDir, "logs", "dev.log"),
		lockPath:        filepath.Join(devDir, "run", "lock"),
		sessionPath:     filepath.Join(devDir, "run", "session.json"),
		daemonPort:      port,
		workerPort:      workerPort,
		runner:          opts.Runner,
		requiresWorker:  requiresWorker,
		workerLabels:    labels,
		primaryPipeline: primary,
		contextPort:     ctxPort,
		warning:         warning,
	}, nil
}

func devCheckSandbox(root, rootReal string) error {
	for _, rel := range []string{".sandman", ".sandman/dev"} {
		cur := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect %s: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil || !devWithin(rootReal, resolved) {
				return fmt.Errorf("%s resolves outside the project directory", rel)
			}
		}
		st, serr := os.Stat(cur)
		if serr != nil || !st.IsDir() {
			return fmt.Errorf("%s exists and is not a directory", rel)
		}
	}
	return nil
}

func devWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func devProjectImageRefs(p *project.Project) []string {
	if p == nil {
		return nil
	}
	seen := map[string]bool{}
	var refs []string
	for _, img := range p.Images {
		ref := strings.TrimSpace(img.Ref)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	return refs
}

func devPrimaryOutputBranch(p *project.Project, primary string) string {
	branch := "master"
	if p == nil {
		return branch
	}
	for _, pl := range p.Pipelines {
		if pl.Name == primary && strings.TrimSpace(pl.OutputBranch) != "" {
			return strings.TrimSpace(pl.OutputBranch)
		}
	}
	return branch
}

func devPrerequisiteSummary(pre *devPreflight) string {
	if pre == nil {
		return ""
	}
	var parts []string
	if pre.requiresWorker {
		labels := "(none)"
		if len(pre.workerLabels) > 0 {
			labels = strings.Join(pre.workerLabels, ",")
		}
		parts = append(parts, fmt.Sprintf("docker=ok (required for placed pipeline labels=%s)", labels))
		parts = append(parts, fmt.Sprintf("worker=%s labels=%s", devWorkerName(pre.project.Name), labels))
	} else {
		parts = append(parts, "docker=not required (no placed pipelines)")
		parts = append(parts, "worker=none")
	}
	if images := devProjectImageRefs(pre.project); len(images) > 0 {
		parts = append(parts, "images="+strings.Join(images, ","))
	}
	return strings.Join(parts, "; ")
}

func projectHasPipeline(p *project.Project, name string) bool {
	for _, pl := range p.Pipelines {
		if pl.Name == name {
			return true
		}
	}
	return false
}

func devWorkerRequirements(p *project.Project) (bool, []string) {
	required := false
	labelSet := map[string]bool{}
	gpuProfiles := map[string]bool{}
	for _, r := range p.Resources {
		if r.Requests != nil && r.Requests.GPU != nil && *r.Requests.GPU > 0 {
			gpuProfiles[r.Name] = true
		}
	}
	for _, pl := range p.Pipelines {
		if label := strings.TrimSpace(pl.Placement); label != "" {
			required = true
			labelSet[label] = true
		}
		if pl.Resources != "" && gpuProfiles[pl.Resources] {
			required = true
		}
	}
	labels := make([]string, 0, len(labelSet))
	for label := range labelSet {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	return required, labels
}

func devPortFree(port int) error {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return ln.Close()
}

func devEphemeralPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

// readDevContextPort returns the port of a valid loopback dev context in
// .sandman/contexts.yaml, or 0 when the file is absent or invalid.
func readDevContextPort(root string) (int, error) {
	data, err := os.ReadFile(filepath.Join(root, ".sandman", "contexts.yaml"))
	if err != nil {
		return 0, err
	}
	var doc struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Contexts   map[string]struct {
			Address          string `yaml:"address"`
			Project          string `yaml:"project"`
			AuthUser         string `yaml:"authUser"`
			AuthPasswordEnv  string `yaml:"authPasswordEnv"`
			AuthPasswordFile string `yaml:"authPasswordFile"`
		} `yaml:"contexts"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return 0, nil
	}
	if doc.APIVersion != devContextAPI || doc.Kind != devContextKind {
		return 0, nil
	}
	dev, ok := doc.Contexts["dev"]
	if !ok {
		return 0, nil
	}
	if dev.Project != "" && !templates.ValidateProjectName(dev.Project) {
		return 0, nil
	}
	host, portStr, err := net.SplitHostPort(dev.Address)
	if err != nil {
		return 0, nil
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return 0, nil
	}
	switch host {
	case "127.0.0.1", "localhost", "::1":
	default:
		return 0, nil
	}
	return port, nil
}
