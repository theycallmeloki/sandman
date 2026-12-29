// Package runner executes individual jobs in containers or local processes.
package runner

import (
	"io"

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
// image concept (Process) does not implement it, and a failed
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
