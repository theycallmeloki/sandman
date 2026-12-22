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

// Test seams for preflight checks.
var (
	devDockerCheck = func() error {
		if _, err := exec.LookPath("docker"); err != nil {
			return fmt.Errorf("docker CLI not found on PATH: install Docker and ensure the docker command is available: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", "version").CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				msg = err.Error()
			}
			if i := strings.IndexByte(msg, '\n'); i >= 0 {
				msg = msg[:i]
			}
			if len(msg) > 240 {
				msg = msg[:237] + "..."
			}
			return fmt.Errorf("container runtime unavailable: docker version failed: %s", msg)
		}
		return nil
	}
	devLookupContextPort = readDevContextPort
)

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
		if err := devDockerCheck(); err != nil {
			reason := "GPU request"
			if len(labels) > 0 {
				reason = "placement labels=" + strings.Join(labels, ",")
			}
			details := "docker is required for placed pipelines (" + reason + ")"
			if images := devProjectImageRefs(p); len(images) > 0 {
				details += "; images=" + strings.Join(images, ",")
			}
			return nil, devOpErr(fmt.Errorf("prerequisite failed: %s: %w; start the Docker daemon (`docker version` must succeed), ensure the image(s) are present or pullable, then re-run `sandman dev --once`", details, err))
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
			return nil, devOpErr(fmt.Errorf("daemon port %d on 127.0.0.1 is unavailable (%v); choose another with --port", port, err))
		}
	}
	workerPort := opts.WorkerPort
	if workerPort != 0 {
		if err := devPortFree(workerPort); err != nil {
			return nil, devOpErr(fmt.Errorf("worker port %d on 127.0.0.1 is unavailable (%v); choose another with --worker-port", workerPort, err))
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
