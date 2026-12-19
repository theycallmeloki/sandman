package quality

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"sandman/internal/project"
)

// limitedBuffer captures at most max bytes of command output and records
// whether more was discarded.
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	max       int
	truncated bool
}

func newLimitedBuffer(max int) *limitedBuffer {
	return &limitedBuffer{max: max}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.max - b.buf.Len()
	if remaining > 0 {
		if len(p) <= remaining {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:remaining])
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *limitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func runCommand(ctx context.Context, ev Evaluation, spec CheckSpec) CheckResult {
	start := time.Now()
	res := CheckResult{
		Name:   spec.Name,
		Type:   TypeCommand,
		Status: StatusPassed,
		Passed: true,
	}
	fail := func(reason string) {
		res.Passed = false
		res.Status = StatusFailed
		res.Reason = reason
	}
	finish := func() CheckResult {
		res.Duration, res.DurationMs = durationFrom(start)
		return res
	}

	if len(spec.Command) == 0 {
		fail("custom check has no command")
		return finish()
	}
	timeout := project.QualityDefaultCheckTimeout
	if spec.Timeout != "" {
		d, err := time.ParseDuration(spec.Timeout)
		if err != nil || d <= 0 || d > project.MaxQualityCheckTimeout {
			fail(fmt.Sprintf("invalid timeout %q", spec.Timeout))
			return finish()
		}
		timeout = d
	}
	// A custom check may never outlive the job's remaining deadline: when
	// the shared execution context carries a sooner deadline, the check
	// timeout is bounded by that remaining budget and the evidence records
	// both the configured and effective timeout.
	effectiveTimeout := timeout
	deadlineBound := false
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			res.Limit = map[string]any{
				"expectedExitCode":  expectedExitCodeValue(spec),
				"timeout":           timeout.String(),
				"effectiveTimeout":  "0s",
				"boundedByDeadline": true,
			}
			res.Timeout = true
			res.Observed = map[string]any{"timedOut": true, "jobDeadline": true}
			fail("check cancelled at job deadline (no remaining time)")
			return finish()
		}
		if remaining < effectiveTimeout {
			effectiveTimeout = remaining
			deadlineBound = true
		}
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			res.Timeout = true
			res.Observed = map[string]any{"timedOut": true, "jobDeadline": true}
			fail("check cancelled at job deadline")
		} else {
			res.Observed = map[string]any{"canceled": true}
			fail("check cancelled")
		}
		return finish()
	}
	expected := project.QualityDefaultExpectedExitCode
	if spec.ExpectedExitCode != nil {
		expected = *spec.ExpectedExitCode
	}
	res.Limit = map[string]any{
		"expectedExitCode": expected,
		"timeout":          timeout.String(),
	}
	if deadlineBound {
		res.Limit["effectiveTimeout"] = effectiveTimeout.Round(time.Millisecond).String()
		res.Limit["boundedByDeadline"] = true
	}

	redSecrets := append([]string(nil), ev.RedactSecrets...)
	redSecrets = append(redSecrets, secretsFromEnv(ev.ExtraEnv)...)
	red := newRedactor(redSecrets)

	base := ev.WorkRoot
	if base == "" {
		base = os.TempDir()
	} else if _, err := os.Stat(base); err != nil {
		if err := os.MkdirAll(base, 0o755); err != nil {
			fail("create check work root: " + err.Error())
			return finish()
		}
	}
	tmpDir, err := os.MkdirTemp(base, "sandman-quality-*")
	if err != nil {
		fail("create isolated work directory: " + err.Error())
		return finish()
	}
	defer os.RemoveAll(tmpDir)

	workOut := filepath.Join(tmpDir, "out")
	tmpHome := filepath.Join(tmpDir, "tmp")
	if err := os.MkdirAll(workOut, 0o755); err != nil {
		fail("create isolated output directory: " + err.Error())
		return finish()
	}
	if err := os.MkdirAll(tmpHome, 0o755); err != nil {
		fail("create isolated temp directory: " + err.Error())
		return finish()
	}
	if strings.TrimSpace(ev.OutDir) != "" {
		if err := copyOutputTree(ev.OutDir, workOut); err != nil {
			fail("stage output for check: " + err.Error())
			return finish()
		}
	}

	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmpHome,
		"TMPDIR=" + tmpHome,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
	}
	env = append(env, ev.ExtraEnv...)

	cctx, cancel := context.WithTimeout(ctx, effectiveTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, spec.Command[0], spec.Command[1:]...)
	cmd.Dir = workOut
	cmd.Env = env
	// Run the command in its own process group so a timeout/cancel also
	// terminates children it spawned.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	out := newLimitedBuffer(MaxLogBytes)
	cmd.Stdout = out
	cmd.Stderr = out

	runErr := cmd.Run()
	cctxErr := cctx.Err()
	parentDeadline := errors.Is(ctx.Err(), context.DeadlineExceeded)
	if !parentDeadline && ctx.Err() != nil {
		if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
			parentDeadline = true
		}
	}
	parentCanceled := ctx.Err() != nil && !parentDeadline
	timedOut := cctxErr == context.DeadlineExceeded && !parentDeadline

	res.Logs = red.text(out.String())
	res.LogsTruncated = out.Truncated()
	if res.LogsTruncated && res.Logs != "" && !strings.HasSuffix(res.Logs, "\n") {
		res.Logs += "\n"
	}

	switch {
	case parentDeadline:
		// The shared job deadline expired (possibly before the custom
		// check's own timeout): report the deadline-bound cancellation,
		// never as a standalone check timeout.
		res.Timeout = true
		res.Observed = map[string]any{"timedOut": true, "jobDeadline": true}
		fail(fmt.Sprintf("check cancelled at job deadline after %s", effectiveTimeout.Round(time.Millisecond)))
	case timedOut:
		res.Timeout = true
		res.Observed = map[string]any{"timedOut": true}
		fail(fmt.Sprintf("check timed out after %s", timeout))
	case parentCanceled:
		res.Observed = map[string]any{"canceled": true}
		fail("check cancelled")
	case runErr != nil && cmd.ProcessState == nil:
		// The executable could not be started (missing binary, permission,
		// bad working directory): a crash before any user code ran.
		res.Crashed = true
		res.Observed = map[string]any{"started": false}
		fail("check crashed: failed to start: " + runErr.Error())
	default:
		exitCode := 0
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		if cmd.ProcessState != nil {
			if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				res.Crashed = true
				ec := exitCode
				res.ExitCode = &ec
				res.Observed = map[string]any{
					"exitCode": exitCode,
					"signal":   ws.Signal().String(),
				}
				fail("check crashed: terminated by signal " + ws.Signal().String())
				break
			}
		}
		code := exitCode
		res.ExitCode = &code
		res.Observed = map[string]any{"exitCode": exitCode}
		if exitCode != expected {
			fail(fmt.Sprintf("check exited with code %d; expected %d", exitCode, expected))
		}
	}

	if spec.Artifact != "" {
		artifact, aerr := captureArtifact(workOut, spec.Artifact, red)
		if aerr != nil {
			if res.Passed {
				fail("capture artifact: " + aerr.Error())
			} else {
				if res.Details == nil {
					res.Details = map[string]any{}
				}
				res.Details["artifactError"] = aerr.Error()
			}
		} else {
			res.Artifact = artifact
		}
	}
	return finish()
}

// copyOutputTree copies regular files from src into dst so a custom check can
// inspect outputs without modifying the staged job output. Non-regular
// entries (symlinks, devices) are ignored, matching Snapshot's policy.
func expectedExitCodeValue(spec CheckSpec) int {
	if spec.ExpectedExitCode != nil {
		return *spec.ExpectedExitCode
	}
	return project.QualityDefaultExpectedExitCode
}

func copyOutputTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", src)
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == src {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		outFile, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(outFile, in)
		closeErr := outFile.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func captureArtifact(workOut, rel string, red redactor) (*Artifact, error) {
	full, err := pathInDir(workOut, rel)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("artifact %q not found", rel)
		}
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("artifact %q is not a regular file", rel)
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxArtifactBytes+1))
	if err != nil {
		return nil, err
	}
	art := &Artifact{Path: rel, Size: fi.Size()}
	truncated := len(data) > MaxArtifactBytes
	if truncated {
		data = data[:MaxArtifactBytes]
		art.Truncated = true
	}
	if !truncated && json.Valid(data) {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err == nil {
			redacted := red.jsonValue(v)
			if b, err := json.Marshal(redacted); err == nil {
				art.JSON = b
				return art, nil
			}
		}
	}
	art.Text = red.text(string(data))
	return art, nil
}
