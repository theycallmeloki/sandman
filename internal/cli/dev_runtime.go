package cli

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/project"
)

type devRun struct {
	opts       DevOptions
	pre        *devPreflight
	client     *client.Client
	lock       *devLock
	sessionID  string
	token      string
	workerPort int
	daemon     *devChild
	worker     *devChild
	devLog     *os.File
	startedAt  string
}

func devWorkerName(project string) string {
	return "sandman-dev-" + strings.ReplaceAll(strings.TrimSpace(project), " ", "-")
}

func devDaemonName(project string) string {
	return devWorkerName(project) + "-daemon"
}

func (r *devRun) address() string {
	return fmt.Sprintf("127.0.0.1:%d", r.pre.daemonPort)
}

func (r *devRun) apiBase() string {
	return "http://" + r.address()
}

func (r *devRun) dashboardURL() string {
	return r.apiBase() + "/"
}

func (r *devRun) logs() DevLogPaths {
	return DevLogPaths{Daemon: r.pre.daemonLog, Worker: r.pre.workerLog}
}

func (r *devRun) workerInfo() DevWorkerInfo {
	labels := append([]string{}, r.pre.workerLabels...)
	if labels == nil {
		labels = []string{}
	}
	return DevWorkerInfo{Name: devWorkerName(r.pre.project.Name), Labels: labels}
}

func (r *devRun) logf(format string, args ...any) {
	if r.devLog == nil {
		return
	}
	line := fmt.Sprintf("%s dev: %s\n", time.Now().UTC().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
	_, _ = r.devLog.WriteString(line)
}

func devNewRun(opts DevOptions, pre *devPreflight) (*devRun, *devError) {
	sessionID, err := devRandomHex(16)
	if err != nil {
		return nil, devOpErr(fmt.Errorf("generate session id: %w", err))
	}
	token, err := devRandomHex(24)
	if err != nil {
		return nil, devOpErr(fmt.Errorf("generate worker token: %w", err))
	}
	lock, err := devAcquireLock(pre, opts.Clean, sessionID)
	if err != nil {
		return nil, devOpErr(err)
	}
	r := &devRun{
		opts:       opts,
		pre:        pre,
		client:     client.New(fmt.Sprintf("127.0.0.1:%d", pre.daemonPort)),
		lock:       lock,
		sessionID:  sessionID,
		token:      token,
		workerPort: pre.workerPort,
		startedAt:  time.Now().UTC().Format(time.RFC3339Nano),
	}
	lf, err := os.OpenFile(pre.devLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		_ = devReleaseLockAndSession(pre)
		return nil, devOpErr(fmt.Errorf("open dev log %s: %w", pre.devLog, err))
	}
	r.devLog = lf
	r.logf("session %s starting in %s", sessionID, pre.devDir)

	failStart := func(err error) (*devRun, *devError) {
		r.logf("startup failed: %v", err)
		if r.worker != nil {
			_, _, _ = r.worker.stop(5 * time.Second)
		}
		if r.daemon != nil {
			_, _, _ = r.daemon.stop(20 * time.Second)
		}
		_ = devReleaseLockAndSession(pre)
		if r.devLog != nil {
			_ = r.devLog.Close()
			r.devLog = nil
		}
		err = fmt.Errorf("startup failed: %w; logs: daemon=%s worker=%s dev=%s; inspect the logs, fix the cause, then re-run `sandman dev`",
			err, pre.daemonLog, pre.workerLog, pre.devLog)
		return nil, devOpErr(err)
	}

	env := devChildEnv(pre, sessionID, token)
	daemonArgs := []string{
		"daemon",
		"-state", pre.stateDir,
		"-port", strconv.Itoa(pre.daemonPort),
		"-name", devDaemonName(pre.project.Name),
		"-runner", pre.runner,
		"-bind", "127.0.0.1",
		"-no-mdns",
	}
	daemon, err := devStartChild("daemon", pre.daemonLog, env, daemonArgs...)
	if err != nil {
		return failStart(err)
	}
	r.daemon = daemon
	if err := r.waitDaemonVersion(30 * time.Second); err != nil {
		tail := devLogTail(pre.daemonLog, 20, 4096)
		if tail != "" {
			err = fmt.Errorf("%w\n%v", err, tail)
		}
		return failStart(err)
	}

	if pre.requiresWorker {
		workerArgs := []string{
			"worker",
			"-control", r.apiBase(),
			"-port", strconv.Itoa(pre.workerPort),
			"-name", devWorkerName(pre.project.Name),
		}
		for _, label := range pre.workerLabels {
			workerArgs = append(workerArgs, "-label", label)
		}
		worker, err := devStartChild("worker", pre.workerLog, env, workerArgs...)
		if err != nil {
			return failStart(err)
		}
		r.worker = worker
	}
	if err := r.writeSession(); err != nil {
		return failStart(fmt.Errorf("write dev session: %w", err))
	}
	if pre.requiresWorker {
		if err := r.waitWorkerRegistered(30 * time.Second); err != nil {
			tail := devLogTail(pre.workerLog, 20, 4096)
			if tail != "" {
				err = fmt.Errorf("%w\n%v", err, tail)
			}
			return failStart(err)
		}
	}
	return r, nil
}

func (r *devRun) waitDaemonVersion(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if r.daemon.isExited() {
			return fmt.Errorf("daemon exited before becoming ready")
		}
		if _, err := r.client.Version(); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not answer /api/v1/version within %s", timeout)
}

func (r *devRun) waitWorkerRegistered(timeout time.Duration) error {
	name := devWorkerName(r.pre.project.Name)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if r.worker.isExited() {
			return fmt.Errorf("worker exited before registering")
		}
		hosts, err := r.client.Hosts()
		if err == nil {
			for _, h := range hosts {
				if h.Name != name {
					continue
				}
				if !devLabelsCover(h.Labels, r.pre.workerLabels) {
					continue
				}
				if _, portStr, err := net.SplitHostPort(h.Addr); err == nil {
					if p, err := strconv.Atoi(portStr); err == nil {
						r.workerPort = p
						_ = r.writeSession()
					}
				}
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("worker %q did not register within %s", name, timeout)
}

func devLabelsCover(have, want []string) bool {
	set := map[string]bool{}
	for _, l := range have {
		set[l] = true
	}
	for _, l := range want {
		if !set[l] {
			return false
		}
	}
	return true
}

func (r *devRun) writeSession() error {
	var workerPID int
	var workerStart string
	if r.worker != nil {
		workerPID = r.worker.pid
		workerStart = r.worker.startIdentity
	}
	var daemonPID int
	var daemonStart string
	if r.daemon != nil {
		daemonPID = r.daemon.pid
		daemonStart = r.daemon.startIdentity
	}
	sess := &devSession{
		SchemaVersion: 1,
		SessionID:     r.sessionID,
		Project:       r.pre.project.Name,
		DevDir:        r.pre.devDir,
		DaemonPID:     daemonPID,
		DaemonStartID: daemonStart,
		DaemonPort:    r.pre.daemonPort,
		WorkerPID:     workerPID,
		WorkerStartID: workerStart,
		WorkerPort:    r.workerPort,
		BootID:        devBootID(),
		Started:       r.startedAt,
	}
	return devWriteJSONAtomic(r.pre.sessionPath, sess, 0o600)
}

func (r *devRun) apply() (*project.ApplyResult, error) {
	res, err := project.ApplyLive(r.client, r.pre.project, r.pre.projectFile)
	if err != nil {
		return nil, err
	}
	r.logf("applied project %s (noChanges=%t transaction=%s)", res.Project, res.NoChanges, res.TransactionID)
	return res, nil
}

// cleanup stops the worker then the daemon, verifies processes and the
// daemon port are gone, and removes the lock/session (plus dev state when
// cleanExit and --clean are both set).
func (r *devRun) cleanup(cleanExit bool) (DevCleanupSummary, error) {
	var sum DevCleanupSummary
	var failures []string
	if r.worker != nil {
		stopped, forced, err := r.worker.stop(5 * time.Second)
		if forced {
			r.logf("worker ignored grace period; SIGKILL sent")
		}
		sum.WorkerStopped = stopped
		if err != nil {
			failures = append(failures, err.Error())
		}
	} else {
		sum.WorkerStopped = true
	}
	if r.daemon != nil {
		stopped, forced, err := r.daemon.stop(20 * time.Second)
		if forced {
			r.logf("daemon ignored grace period; SIGKILL sent")
		}
		sum.DaemonStopped = stopped
		if err != nil {
			failures = append(failures, err.Error())
		}
	} else {
		sum.DaemonStopped = true
	}
	if r.worker != nil && devProcessAlive(r.worker.pid) {
		sum.WorkerStopped = false
		failures = append(failures, fmt.Sprintf("worker pid %d is still running", r.worker.pid))
	}
	if r.daemon != nil && devProcessAlive(r.daemon.pid) {
		sum.DaemonStopped = false
		failures = append(failures, fmt.Sprintf("daemon pid %d is still running", r.daemon.pid))
	}
	if sum.DaemonStopped {
		if err := devPortReleased(r.pre.daemonPort); err != nil {
			failures = append(failures, fmt.Sprintf("daemon port %d is still in use: %v", r.pre.daemonPort, err))
		}
	}
	childrenGone := sum.DaemonStopped && sum.WorkerStopped
	if childrenGone {
		if cleanExit && r.opts.Clean && len(failures) == 0 {
			if err := devRemoveOwnedPaths(r.pre); err != nil {
				failures = append(failures, fmt.Sprintf("remove dev state: %v", err))
			} else {
				sum.StateRemoved = true
			}
		} else {
			if err := devReleaseLockAndSession(r.pre); err != nil {
				failures = append(failures, fmt.Sprintf("release dev lock: %v", err))
			}
		}
	}
	if r.devLog != nil {
		r.logf("cleanup complete daemonStopped=%t workerStopped=%t stateRemoved=%t", sum.DaemonStopped, sum.WorkerStopped, sum.StateRemoved)
		_ = r.devLog.Close()
		r.devLog = nil
	}
	if len(failures) > 0 {
		return sum, errors.New(strings.Join(failures, "; "))
	}
	return sum, nil
}
