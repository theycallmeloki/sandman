package cli

// `sandman dev`: run a project in an isolated local dev environment under
// .sandman/dev, bootstrap deterministic sample data, execute the primary
// pipeline, and (without --once) watch project/data changes for safe reload.

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// NewDevCmd constructs the `sandman dev` verb.
func NewDevCmd() *cobra.Command {
	var (
		port       int
		workerPort int
		once       bool
		clean      bool
		timeout    time.Duration
		runner     string
		asJSON     bool
	)
	cmd := &cobra.Command{
		Use:   "dev [sandman.yaml]",
		Short: "run a project in an isolated local dev environment",
		Long: "Start an isolated control plane and worker under .sandman/dev, apply the\n" +
			"project, bootstrap template sample data, execute the primary pipeline, and\n" +
			"(without --once) watch sandman.yaml and sample data for safe reloads.\n" +
			"Dev binds loopback only, disables mDNS, strips host SANDMAN_* state/auth from\n" +
			"child processes, and leaves host-global state untouched. See\n" +
			"docs/adr/0003-project-workflow-ux.md.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
					fmt.Errorf("dev accepts at most one project file argument"), false)
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			portSet := cmd.Flags().Changed("port")
			if portSet && (port < 0 || port > 65535) {
				return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
					fmt.Errorf("invalid --port %d: must be 0 (ephemeral) or 1..65535", port), false)
			}
			workerPortSet := cmd.Flags().Changed("worker-port")
			if workerPort < 0 || workerPort > 65535 {
				return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
					fmt.Errorf("invalid --worker-port %d: must be 0 (ephemeral) or 1..65535", workerPort), false)
			}
			if timeout <= 0 {
				return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
					fmt.Errorf("invalid --timeout %s: must be positive", timeout), false)
			}
			if runner != "container" && runner != "process" {
				return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
					fmt.Errorf("invalid --runner %q: choose container or process", runner), false)
			}
			file := "./sandman.yaml"
			if len(args) == 1 {
				file = args[0]
			}
			opts := DevOptions{
				File:          file,
				Port:          port,
				PortSet:       portSet,
				WorkerPort:    workerPort,
				WorkerPortSet: workerPortSet,
				Once:          once,
				Clean:         clean,
				Timeout:       timeout,
				Runner:        runner,
				JSON:          asJSON,
			}
			return runDev(cmd, opts)
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "dev control-plane port on 127.0.0.1 (default: contexts.dev port or 14242; 0 = ephemeral)")
	cmd.Flags().IntVar(&workerPort, "worker-port", 0, "dev worker exec port on 127.0.0.1 (0 = ephemeral)")
	cmd.Flags().BoolVar(&once, "once", false, "run bootstrap, apply, and the primary pipeline once, then stop cleanly")
	cmd.Flags().BoolVar(&clean, "clean", false, "remove dev-owned state/logs on start and clean exit")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "--once job wait timeout")
	cmd.Flags().StringVar(&runner, "runner", "container", "daemon local runner for unplaced pipelines: container or process")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit DevSummary (--once) or JSON Lines events")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func devOnceProgress(cmd *cobra.Command, opts DevOptions, format string, args ...any) {
	if opts.JSON || !opts.Once {
		return
	}
	fmt.Fprintf(cmd.OutOrStdout(), format+"\n", args...)
}

func runDev(cmd *cobra.Command, opts DevOptions) error {
	devOnceProgress(cmd, opts, "phase 1/6 preflight: checking project and prerequisites")
	pre, derr := devPreflightRun(opts)
	if derr != nil {
		return reportDevError(cmd, opts.JSON, derr)
	}
	if !opts.JSON && opts.Once {
		fmt.Fprintf(cmd.OutOrStdout(), "prerequisites: %s\n", devPrerequisiteSummary(pre))
		target := fmt.Sprintf("launching local control plane at 127.0.0.1:%d", pre.daemonPort)
		if pre.requiresWorker {
			target += " and worker " + devWorkerName(pre.project.Name)
			if len(pre.workerLabels) > 0 {
				target += " labels=" + strings.Join(pre.workerLabels, ",")
			}
		}
		fmt.Fprintf(cmd.OutOrStdout(), "phase 2/6 start: %s\n", target)
	}
	r, derr := devNewRun(opts, pre)
	if derr != nil {
		return reportDevError(cmd, opts.JSON, derr)
	}
	if opts.Once {
		return runDevOnce(cmd, opts, r)
	}
	return runDevWatch(cmd, opts, r)
}

func reportDevError(cmd *cobra.Command, jsonMode bool, derr *devError) error {
	if derr == nil {
		return nil
	}
	if derr.report != nil && !jsonMode {
		for _, d := range derr.report.Diagnostics {
			loc := derr.file
			if d.Line > 0 {
				loc += ":" + strconv.Itoa(d.Line)
			}
			if d.Path != "" {
				loc += ": " + d.Path
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "sandman: dev: %s: %s\n", loc, d.Message)
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "sandman: dev: %s: %d error(s)\n", derr.file, len(derr.report.Diagnostics))
		return failProduct(cmd, false, derr.code, derr.exitCode, 0, derr.err, true)
	}
	return failProduct(cmd, jsonMode, derr.code, derr.exitCode, 0, derr.err, false)
}

func devBaseSummary(r *devRun, bootstrap DevBootstrapSummary, applied *DevAppliedSummary) *DevSummary {
	if applied == nil {
		applied = devAppliedSummary(nil)
	}
	sum := &DevSummary{
		SchemaVersion: DevSummarySchemaVersion,
		Project:       r.pre.project.Name,
		Directory:     r.pre.root,
		Context:       "dev",
		Address:       r.address(),
		DashboardURL:  r.dashboardURL(),
		StateDir:      r.pre.stateDir,
		Logs:          r.logs(),
		Worker:        r.workerInfo(),
		Bootstrap:     bootstrap,
		Applied:       *applied,
		prerequisites: devPrerequisiteSummary(r.pre),
		outputRepo:    r.pre.primaryPipeline,
		outputBranch:  devPrimaryOutputBranch(r.pre.project, r.pre.primaryPipeline),
		devLog:        r.pre.devLog,
	}
	if r.pre.manifest != nil && len(r.pre.manifest.SampleData) > 0 {
		sum.sampleDir = r.pre.manifest.SampleData[0].Dir
	}
	return sum
}

func devWriteSummary(cmd *cobra.Command, opts DevOptions, sum *DevSummary) error {
	if opts.JSON {
		return writeVersionedJSON(cmd.OutOrStdout(), DevSummarySchemaVersion, sum)
	}
	renderDevSummary(cmd.OutOrStdout(), sum)
	return nil
}

func runDevOnce(cmd *cobra.Command, opts DevOptions, r *devRun) error {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	startupFail := func(err error) error {
		_, cerr := r.cleanup(false)
		if cerr != nil {
			err = fmt.Errorf("%w; cleanup: %v", err, cerr)
		}
		err = fmt.Errorf("%w; logs: daemon=%s worker=%s dev=%s; inspect the logs, fix the cause, then re-run `sandman dev --once`",
			err, r.pre.daemonLog, r.pre.workerLog, r.pre.devLog)
		return failProduct(cmd, opts.JSON, ErrorCodeOperation, 1, 0, fmt.Errorf("dev: %w", err), false)
	}

	devOnceProgress(cmd, opts, "phase 3/6 apply: deploying project %s", r.pre.project.Name)
	applied, err := r.apply()
	if err != nil {
		return startupFail(fmt.Errorf("apply: %w", err))
	}
	devOnceProgress(cmd, opts, "phase 4/6 bootstrap: publishing sample data")
	bootstrap, err := devBootstrap(r.pre, r.client)
	if err != nil {
		return startupFail(fmt.Errorf("bootstrap: %w", err))
	}
	devOnceProgress(cmd, opts, "phase 5/6 run: executing primary pipeline %s (timeout %s)", r.pre.primaryPipeline, opts.Timeout)
	job, err := devEnsurePrimaryJob(r.pre, r.client)
	if err != nil {
		return startupFail(fmt.Errorf("start primary pipeline: %w", err))
	}

	var timedOut bool
	var interrupted os.Signal
	var childFailed error
	deadline := time.Now().Add(opts.Timeout)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

waitLoop:
	for !isTerminalJob(job.State) {
		select {
		case sig := <-sigCh:
			interrupted = sig
			break waitLoop
		case <-r.daemon.done:
			childFailed = fmt.Errorf("daemon exited unexpectedly: %s", devLogTail(r.pre.daemonLog, 20, 2048))
			break waitLoop
		case <-childDone(r.worker):
			childFailed = fmt.Errorf("worker exited unexpectedly: %s", devLogTail(r.pre.workerLog, 20, 2048))
			break waitLoop
		case <-ticker.C:
			cur, ierr := r.client.InspectJob(job.ID)
			if ierr != nil {
				childFailed = fmt.Errorf("inspect job %s: %w", job.ID, ierr)
				break waitLoop
			}
			job = &cur
			if time.Now().After(deadline) && !isTerminalJob(job.State) {
				timedOut = true
				break waitLoop
			}
		}
	}

	errMsg := ""
	if childFailed != nil {
		errMsg = childFailed.Error()
	} else if timedOut {
		errMsg = fmt.Sprintf("job %s did not settle within %s (last state %s)", job.ID, opts.Timeout, job.State)
	} else if interrupted != nil {
		errMsg = fmt.Sprintf("interrupted by %s", interrupted)
	} else if job.State != "success" {
		errMsg = fmt.Sprintf("job %s ended in state %s", job.ID, job.State)
		if job.Reason != "" {
			errMsg += ": " + job.Reason
		}
	}

	var outputFiles []string
	if !opts.JSON && job.State == "success" && job.OutputCommit != "" {
		if files, ferr := r.client.ListFiles(job.OutputCommit); ferr == nil {
			for _, f := range files {
				outputFiles = append(outputFiles, f.Path)
			}
			sort.Strings(outputFiles)
		}
	}

	devOnceProgress(cmd, opts, "phase 6/6 cleanup: stopping local environment")
	cleanupSum, cleanupErr := r.cleanup(true)
	if cleanupErr != nil {
		errMsg = strings.TrimSpace(errMsg + "; cleanup: " + cleanupErr.Error())
	}
	if errMsg != "" && !strings.Contains(errMsg, "logs:") {
		errMsg += fmt.Sprintf("; logs: daemon=%s worker=%s dev=%s", r.pre.daemonLog, r.pre.workerLog, r.pre.devLog)
	}

	jobSum := devJobSummary(job)
	if timedOut && jobSum.Reason == "" {
		jobSum.Reason = "timeout"
	}
	sum := devBaseSummary(r, bootstrap, devAppliedSummary(applied))
	sum.Job = jobSum
	sum.Cleanup = cleanupSum
	sum.outputFiles = outputFiles

	if err := devWriteSummary(cmd, opts, sum); err != nil {
		return fmt.Errorf("dev: write summary: %w", err)
	}

	if interrupted != nil && cleanupErr == nil && childFailed == nil && !timedOut {
		code := 130
		if interrupted == syscall.SIGTERM {
			code = 143
		}
		return &productError{code: ErrorCodeOperation, exitCode: code, reported: true}
	}
	if errMsg != "" {
		return failProduct(cmd, opts.JSON, ErrorCodeOperation, 1, 0, errors.New("dev: "+errMsg), opts.JSON)
	}
	return nil
}

func childDone(c *devChild) <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.done
}
