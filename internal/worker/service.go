package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"sandman/internal/execution"
	"sandman/internal/runner"
)

// workerService tracks one container the worker keeps alive: the host
// directory the container serves.
type workerService struct {
	dir string
}

// Services owns the running service containers of one worker.
type Services struct {
	Downloader *Downloader
	mu         sync.Mutex
	active     map[string]*workerService
}

// Start launches a detached container and returns its resolved image digest.
func (s *Services) Start(ctx context.Context, req execution.ServiceStartRequest) (string, error) {
	dir, err := os.MkdirTemp("", "sandman-svc-*")
	if err != nil {
		return "", err
	}
	if err := materializeShippedFiles(dir, req.Files, InputOptions{Context: ctx, Fetcher: s.Downloader}); err != nil {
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
		if runner.IsProvisioningError(string(out)) {
			return "", fmt.Errorf("provisioning failed: %s", strings.TrimSpace(string(out)))
		}
		return "", fmt.Errorf("docker run: %s", strings.TrimSpace(string(out)))
	}
	s.mu.Lock()
	if s.active == nil {
		s.active = make(map[string]*workerService)
	}
	s.active[req.Name] = &workerService{dir: dir}
	s.mu.Unlock()
	// The image is local now. A missing repo digest is explicit unknown:
	// the service still runs, but the worker does not fabricate evidence.
	digest := ""
	if resolved, derr := (runner.Container{}).ImageDigest(image); derr == nil {
		digest = resolved
	}
	return digest, nil
}

// Refresh replaces the running service's served
// input with the shipped files, streaming downloads from the control plane
// when available: the container's mount reflects them immediately, so the
// service serves the new revision without a restart.
func (s *Services) Refresh(ctx context.Context, req execution.ServiceRefreshRequest) error {
	s.mu.Lock()
	svc, ok := s.active[req.Name]
	s.mu.Unlock()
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
	return materializeShippedFiles(svc.dir, req.Files, InputOptions{Context: ctx, Fetcher: s.Downloader})
}

// Stop removes the service container and its materialized
// input; the control plane's proxy then fails to connect and the service
// is gone.
func (s *Services) Stop(name string) {
	s.mu.Lock()
	svc, ok := s.active[name]
	delete(s.active, name)
	s.mu.Unlock()
	if !ok {
		return
	}
	exec.Command("docker", "rm", "-f", name).Run()
	os.RemoveAll(svc.dir)
}

// StopAll removes the services owned by this worker during shutdown.
func (s *Services) StopAll() {
	s.mu.Lock()
	names := make([]string, 0, len(s.active))
	for name := range s.active {
		names = append(names, name)
	}
	s.mu.Unlock()
	for _, name := range names {
		s.Stop(name)
	}
}
