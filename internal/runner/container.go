package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// shQuote quotes one argument for /bin/sh.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ShellCommand renders argv as a shell command with every argument quoted.
func ShellCommand(argv []string) string {
	parts := make([]string, len(argv))
	for i, arg := range argv {
		parts[i] = shQuote(arg)
	}
	return strings.Join(parts, " ")
}

// IsProvisioningError reports whether a failed run never started the
// execution — an environment problem, not a user-code failure.
func IsProvisioningError(tail string) bool {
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

// Container executes runs in throwaway containers (the production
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
type Container struct{}

// Run executes one command in a throwaway container under an explicit
// name, with the spec's mounts and output directory, and returns the exit
// code plus a tail of combined stderr/stdout for failure reporting.
func (Container) Run(spec JobSpec) RunResult {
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
		inner := "cd " + shQuote(workdir) + " && exec " + ShellCommand(spec.Cmd)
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
	if res.Code != 0 && IsProvisioningError(res.Tail) {
		res.ProvisioningErr = fmt.Errorf("%s", strings.TrimSpace(res.Tail))
	}
	// The image is local after the run (the pull happens inside docker
	// run), so the digest resolved here is the immutable content the
	// execution used. A failure to resolve leaves it empty — explicit
	// unknown, never a fabricated digest. Only callers that consume the
	// result as evidence ask for the extra inspect.
	if spec.ResolveImageDigest {
		if digest, err := (Container{}).ImageDigest(image); err == nil {
			res.ImageDigest = digest
		}
	}
	return res
}

// Kill force-kills a running container by name.
func (Container) Kill(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "docker", "kill", name).Run()
}
