package cli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// devExecutable resolves the binary used to launch dev children. Tests may
// replace it with a built CLI binary.
var devExecutable = func() (string, error) { return os.Executable() }

type devLock struct {
	SchemaVersion int    `json:"schemaVersion"`
	SessionID     string `json:"sessionId"`
	PID           int    `json:"pid"`
	DevDir        string `json:"devDir"`
	Started       string `json:"started"`
	BootID        string `json:"bootId,omitempty"`
	StartIdentity string `json:"startIdentity,omitempty"`
}

type devSession struct {
	SchemaVersion int    `json:"schemaVersion"`
	SessionID     string `json:"sessionId"`
	Project       string `json:"project"`
	DevDir        string `json:"devDir"`
	DaemonPID     int    `json:"daemonPid"`
	DaemonStartID string `json:"daemonStartIdentity,omitempty"`
	DaemonPort    int    `json:"daemonPort"`
	WorkerPID     int    `json:"workerPid,omitempty"`
	WorkerStartID string `json:"workerStartIdentity,omitempty"`
	WorkerPort    int    `json:"workerPort,omitempty"`
	BootID        string `json:"bootId,omitempty"`
	Started       string `json:"started"`
}

func devRandomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func devChildEnv(pre *devPreflight, sessionID, token string) []string {
	vals := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || strings.HasPrefix(k, "SANDMAN_") {
			continue
		}
		if devInheritEnvAllowed(k) {
			vals[k] = v
		}
	}
	vals["SANDMAN_STATE"] = pre.stateDir
	vals["SANDMAN_ADDR"] = fmt.Sprintf("127.0.0.1:%d", pre.daemonPort)
	vals["SANDMAN_WORKER_CACHE_DIR"] = pre.cacheDir
	vals["SANDMAN_WORKER_CACHE_MAX_BYTES"] = "536870912"
	vals["SANDMAN_DEV_DIR"] = pre.devDir
	vals["SANDMAN_DEV_SESSION"] = sessionID
	vals["SANDMAN_WORKER_TOKEN"] = token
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

func devInheritEnvAllowed(key string) bool {
	switch key {
	case "PATH", "HOME", "LANG", "LANGUAGE", "TZ", "TMPDIR", "TMP", "TEMP",
		"DOCKER_HOST", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH",
		"USER", "LOGNAME", "SHELL", "TERM":
		return true
	}
	return strings.HasPrefix(key, "LC_")
}

func devBootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func devProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// devProcessStartIdentity reads the kernel start time for pid (Linux
// /proc/<pid>/stat field 22). Empty means unavailable.
func devProcessStartIdentity(pid int) string {
	if pid <= 0 {
		return ""
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return ""
	}
	fields := strings.Fields(s[i+2:])
	// fields[0] is state (field 3); starttime is field 22, index 19.
	if len(fields) <= 19 {
		return ""
	}
	return fields[19]
}

func devProcessHasEnv(pid int, key, want string) bool {
	if pid <= 0 {
		return false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return false
	}
	for _, kv := range strings.Split(string(data), "\x00") {
		if kv == key+"="+want {
			return true
		}
	}
	return false
}

func devProcessHasCmdline(pid int, needles ...string) bool {
	if pid <= 0 {
		return false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	cmd := string(data)
	for _, n := range needles {
		if !strings.Contains(cmd, n) {
			return false
		}
	}
	return true
}

func devReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// devWriteJSONAtomic writes v as indented JSON with a trailing LF to path.
func devWriteJSONAtomic(path string, v any, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(dir, ".sandman-dev-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type devExistingStatus int

const (
	devExistingNone devExistingStatus = iota
	devExistingStale
	devExistingActive
	devExistingUnverified
)

// devInspectExisting checks lock and session for a live session.
func devInspectExisting(pre *devPreflight) (devExistingStatus, *devLock, *devSession, string) {
	var lock *devLock
	if err := devReadJSON(pre.lockPath, &lock); err == nil && lock != nil {
		if lock.DevDir != "" && lock.DevDir != pre.devDir {
			return devExistingUnverified, lock, nil, fmt.Sprintf("pid %d belongs to dev directory %s, not %s", lock.PID, lock.DevDir, pre.devDir)
		}
		if lock.PID > 0 && devProcessAlive(lock.PID) {
			bootOK := lock.BootID == "" || lock.BootID == devBootID()
			id := devProcessStartIdentity(lock.PID)
			idOK := lock.StartIdentity != "" && id == lock.StartIdentity
			if !bootOK || !idOK {
				return devExistingUnverified, lock, nil, fmt.Sprintf("live pid %d does not match the recorded process identity (manual cleanup: remove %s)", lock.PID, pre.lockPath)
			}
			if !devProcessHasCmdline(lock.PID, "sandman", "dev") {
				return devExistingUnverified, lock, nil, fmt.Sprintf("live pid %d cannot be verified as the dev supervisor for %s (manual cleanup: remove %s)", lock.PID, pre.devDir, pre.lockPath)
			}
			return devExistingActive, lock, nil, fmt.Sprintf("session %s (pid %d)", lock.SessionID, lock.PID)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return devExistingUnverified, nil, nil, fmt.Sprintf("cannot read dev lock %s: %v (manual cleanup: remove %s)", pre.lockPath, err, pre.lockPath)
	}
	var sess *devSession
	if err := devReadJSON(pre.sessionPath, &sess); err == nil && sess != nil {
		for _, ident := range []struct {
			pid int
			id  string
		}{{sess.DaemonPID, sess.DaemonStartID}, {sess.WorkerPID, sess.WorkerStartID}} {
			if ident.pid <= 0 || !devProcessAlive(ident.pid) {
				continue
			}
			idMatches := ident.id != "" && devProcessStartIdentity(ident.pid) == ident.id
			if idMatches && devProcessHasEnv(ident.pid, "SANDMAN_DEV_DIR", pre.devDir) {
				return devExistingActive, lock, sess, fmt.Sprintf("session %s child pid %d", sess.SessionID, ident.pid)
			}
			return devExistingUnverified, lock, sess, fmt.Sprintf("live pid %d from %s cannot be verified for %s (manual cleanup: remove %s)", ident.pid, pre.sessionPath, pre.devDir, pre.lockPath)
		}
	}
	if lock != nil || sess != nil {
		return devExistingStale, lock, sess, ""
	}
	return devExistingNone, nil, nil, ""
}

func devRemoveOwnedPaths(pre *devPreflight) error {
	for _, p := range []string{pre.stateDir, pre.logsDir, pre.runDir, pre.watchDir, pre.cacheDir, pre.bootstrapPath} {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return nil
}

func devAcquireLock(pre *devPreflight, clean bool, sessionID string) (*devLock, error) {
	status, _, _, detail := devInspectExisting(pre)
	switch status {
	case devExistingActive:
		return nil, fmt.Errorf("dev session already running for %s: %s; see %s", pre.root, detail, pre.sessionPath)
	case devExistingUnverified:
		return nil, errors.New(detail)
	case devExistingStale:
		_ = os.Remove(pre.lockPath)
		_ = os.Remove(pre.sessionPath)
	case devExistingNone:
	}
	if clean {
		if err := devRemoveOwnedPaths(pre); err != nil {
			return nil, fmt.Errorf("clean dev state: %w", err)
		}
	}
	for _, dir := range []string{pre.devDir, pre.stateDir, pre.logsDir, pre.runDir, pre.watchDir, pre.cacheDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create dev directory %s: %w", dir, err)
		}
		_ = os.Chmod(dir, 0o700)
	}
	lock := &devLock{
		SchemaVersion: 1,
		SessionID:     sessionID,
		PID:           os.Getpid(),
		DevDir:        pre.devDir,
		Started:       time.Now().UTC().Format(time.RFC3339Nano),
		BootID:        devBootID(),
		StartIdentity: devProcessStartIdentity(os.Getpid()),
	}
	if lock.StartIdentity == "" {
		lock.StartIdentity = "unknown"
	}
	b, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(pre.lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("acquire dev lock %s: %w", pre.lockPath, err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		_ = os.Remove(pre.lockPath)
		return nil, fmt.Errorf("write dev lock: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(pre.lockPath)
		return nil, fmt.Errorf("close dev lock: %w", err)
	}
	return lock, nil
}

func devReleaseLockAndSession(pre *devPreflight) error {
	var firstErr error
	for _, p := range []string{pre.sessionPath, pre.lockPath} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

type devChild struct {
	name          string
	cmd           *exec.Cmd
	pid           int
	startIdentity string
	logPath       string
	done          chan struct{}
	mu            sync.Mutex
	exited        bool
	exitErr       error
}

func devStartChild(name, logPath string, env []string, args ...string) (*devChild, error) {
	exe, err := devExecutable()
	if err != nil {
		return nil, fmt.Errorf("resolve sandman executable: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return nil, err
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open %s log: %w", name, err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	cmd.Stdout = lf
	cmd.Stderr = lf
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	_ = lf.Close()
	c := &devChild{
		name:          name,
		cmd:           cmd,
		pid:           cmd.Process.Pid,
		startIdentity: devProcessStartIdentity(cmd.Process.Pid),
		logPath:       logPath,
		done:          make(chan struct{}),
	}
	go func() {
		err := cmd.Wait()
		c.mu.Lock()
		c.exitErr = err
		c.exited = true
		c.mu.Unlock()
		close(c.done)
	}()
	return c, nil
}

func (c *devChild) isExited() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exited
}

func (c *devChild) stop(grace time.Duration) (bool, bool, error) {
	if c == nil {
		return true, false, nil
	}
	if c.isExited() {
		return true, false, nil
	}
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		if c.isExited() {
			return true, false, nil
		}
		return false, false, fmt.Errorf("signal %s: %w", c.name, err)
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-c.done:
		if devProcessAlive(c.pid) {
			return false, false, fmt.Errorf("%s pid %d still alive after stop", c.name, c.pid)
		}
		return true, false, nil
	case <-timer.C:
	}
	if err := c.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return false, true, fmt.Errorf("kill %s: %w", c.name, err)
	}
	killTimer := time.NewTimer(5 * time.Second)
	defer killTimer.Stop()
	select {
	case <-c.done:
	case <-killTimer.C:
		return false, true, fmt.Errorf("%s pid %d did not exit after SIGKILL", c.name, c.pid)
	}
	if devProcessAlive(c.pid) {
		return false, true, fmt.Errorf("%s pid %d still alive after SIGKILL", c.name, c.pid)
	}
	return true, true, nil
}

func devLogTail(path string, maxLines int, maxBytes int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:]
	}
	lines := strings.Split(strings.TrimRight(string(b), "\r\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func devPortReleased(port int) error {
	if port <= 0 {
		return nil
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return ln.Close()
}
