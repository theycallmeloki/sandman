package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/project"
)

const (
	// DevSummarySchemaVersion is the schema version of the once summary.
	DevSummarySchemaVersion = 1
	// DevEventSchemaVersion is the schema version of streaming events.
	DevEventSchemaVersion = 1
)

// DevOptions are the parsed flags of `sandman dev`.
type DevOptions struct {
	File          string
	Port          int
	PortSet       bool
	WorkerPort    int
	WorkerPortSet bool
	Once          bool
	Clean         bool
	Timeout       time.Duration
	Runner        string
	JSON          bool
}

// DevLogPaths are the absolute log paths surfaced by dev.
type DevLogPaths struct {
	Daemon string `json:"daemon"`
	Worker string `json:"worker"`
}

// DevWorkerInfo describes the dev worker (name and labels).
type DevWorkerInfo struct {
	Name   string   `json:"name"`
	Labels []string `json:"labels"`
}

// DevBootstrapEntry records one published bootstrap mapping.
type DevBootstrapEntry struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Dir         string `json:"dir,omitempty"`
	Commit      string `json:"commit"`
	FilesSHA256 string `json:"filesSha256"`
}

// DevBootstrapSkip records one skipped bootstrap mapping.
type DevBootstrapSkip struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Dir    string `json:"dir,omitempty"`
	Commit string `json:"commit,omitempty"`
	Reason string `json:"reason"`
}

// DevBootstrapSummary is the bootstrap outcome reported by dev.
type DevBootstrapSummary struct {
	Published    []DevBootstrapEntry `json:"published"`
	Skipped      []DevBootstrapSkip  `json:"skipped"`
	CreatedRepos []string            `json:"createdRepos"`
}

// DevAppliedSummary mirrors the apply result fields.
type DevAppliedSummary struct {
	NoChanges        bool                     `json:"noChanges"`
	CreatedRepos     []string                 `json:"createdRepos"`
	CreatedPipelines []project.PipelineChange `json:"createdPipelines"`
	UpdatedPipelines []project.PipelineChange `json:"updatedPipelines"`
	TransactionID    string                   `json:"transactionId,omitempty"`
}

// DevJobSummary is the primary pipeline job's outcome.
type DevJobSummary struct {
	ID           string `json:"id"`
	Pipeline     string `json:"pipeline"`
	State        string `json:"state"`
	OutputCommit string `json:"outputCommit"`
	Reason       string `json:"reason,omitempty"`
}

// DevCleanupSummary reports child and state cleanup.
type DevCleanupSummary struct {
	DaemonStopped bool `json:"daemonStopped"`
	WorkerStopped bool `json:"workerStopped"`
	StateRemoved  bool `json:"stateRemoved"`
}

// DevSummary is the stable schema-version-1 `dev --once --json` document.
type DevSummary struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Project       string              `json:"project"`
	Directory     string              `json:"directory"`
	Context       string              `json:"context"`
	Address       string              `json:"address"`
	DashboardURL  string              `json:"dashboardUrl"`
	StateDir      string              `json:"stateDir"`
	Logs          DevLogPaths         `json:"logs"`
	Worker        DevWorkerInfo       `json:"worker"`
	Bootstrap     DevBootstrapSummary `json:"bootstrap"`
	Applied       DevAppliedSummary   `json:"applied"`
	Job           DevJobSummary       `json:"job"`
	Cleanup       DevCleanupSummary   `json:"cleanup"`
}

// DevReloadResult describes a watch-driven project reload attempt.
type DevReloadResult struct {
	Result      string               `json:"result"`
	Message     string               `json:"message,omitempty"`
	Diagnostics []project.Diagnostic `json:"diagnostics,omitempty"`
	Applied     *DevAppliedSummary   `json:"applied,omitempty"`
}

// DevStoppedResult describes a clean long-running stop.
type DevStoppedResult struct {
	Reason   string            `json:"reason"`
	Signal   string            `json:"signal,omitempty"`
	ExitCode int               `json:"exitCode"`
	Cleanup  DevCleanupSummary `json:"cleanup"`
}

// DevEvent is one streaming JSON Lines event of long-running dev.
type DevEvent struct {
	SchemaVersion   int                  `json:"schemaVersion"`
	Event           string               `json:"event"`
	Project         string               `json:"project,omitempty"`
	Directory       string               `json:"directory,omitempty"`
	Context         string               `json:"context,omitempty"`
	Address         string               `json:"address,omitempty"`
	DashboardURL    string               `json:"dashboardUrl,omitempty"`
	StateDir        string               `json:"stateDir,omitempty"`
	Logs            *DevLogPaths         `json:"logs,omitempty"`
	Worker          *DevWorkerInfo       `json:"worker,omitempty"`
	PrimaryPipeline string               `json:"primaryPipeline,omitempty"`
	SessionID       string               `json:"sessionId,omitempty"`
	Warning         string               `json:"warning,omitempty"`
	Bootstrap       *DevBootstrapSummary `json:"bootstrap,omitempty"`
	Applied         *DevAppliedSummary   `json:"applied,omitempty"`
	Job             *DevJobSummary       `json:"job,omitempty"`
	Reload          *DevReloadResult     `json:"reload,omitempty"`
	Stopped         *DevStoppedResult    `json:"stopped,omitempty"`
	Message         string               `json:"message,omitempty"`
	Diagnostics     []project.Diagnostic `json:"diagnostics,omitempty"`
}

func devAppliedSummary(res *project.ApplyResult) *DevAppliedSummary {
	if res == nil {
		return &DevAppliedSummary{
			CreatedRepos:     []string{},
			CreatedPipelines: []project.PipelineChange{},
			UpdatedPipelines: []project.PipelineChange{},
		}
	}
	out := &DevAppliedSummary{
		NoChanges:        res.NoChanges,
		CreatedRepos:     append([]string{}, res.CreatedRepos...),
		CreatedPipelines: append([]project.PipelineChange{}, res.CreatedPipelines...),
		UpdatedPipelines: append([]project.PipelineChange{}, res.UpdatedPipelines...),
		TransactionID:    res.TransactionID,
	}
	if out.CreatedRepos == nil {
		out.CreatedRepos = []string{}
	}
	if out.CreatedPipelines == nil {
		out.CreatedPipelines = []project.PipelineChange{}
	}
	if out.UpdatedPipelines == nil {
		out.UpdatedPipelines = []project.PipelineChange{}
	}
	return out
}

func devJobSummary(job *client.Job) DevJobSummary {
	if job == nil {
		return DevJobSummary{}
	}
	return DevJobSummary{
		ID:           job.ID,
		Pipeline:     job.Pipeline,
		State:        job.State,
		OutputCommit: job.OutputCommit,
		Reason:       job.Reason,
	}
}

func devEmptyBootstrap() DevBootstrapSummary {
	return DevBootstrapSummary{
		Published:    []DevBootstrapEntry{},
		Skipped:      []DevBootstrapSkip{},
		CreatedRepos: []string{},
	}
}

func writeDevEvent(cmd *cobra.Command, ev *DevEvent) error {
	ev.SchemaVersion = DevEventSchemaVersion
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	b = redactJSONBytes(b)
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(b)); err != nil {
		return err
	}
	return nil
}

func renderDevBanner(w io.Writer, ev *DevEvent) {
	fmt.Fprintf(w, "project: %s (%s)\n", ev.Project, ev.Directory)
	fmt.Fprintf(w, "context: %s (%s)\n", ev.Context, ev.Address)
	fmt.Fprintf(w, "dashboard: %s\n", ev.DashboardURL)
	fmt.Fprintf(w, "state: %s\n", ev.StateDir)
	if ev.Logs != nil {
		fmt.Fprintf(w, "logs: daemon=%s worker=%s\n", ev.Logs.Daemon, ev.Logs.Worker)
	}
	if ev.Worker != nil {
		labels := "(none)"
		if len(ev.Worker.Labels) > 0 {
			labels = strings.Join(ev.Worker.Labels, ",")
		}
		fmt.Fprintf(w, "worker: %s labels=%s\n", ev.Worker.Name, labels)
	}
	fmt.Fprintf(w, "primary pipeline: %s\n", ev.PrimaryPipeline)
	if ev.Warning != "" {
		fmt.Fprintf(w, "warning: %s\n", ev.Warning)
	}
	_, _ = fmt.Fprintln(w, "press Ctrl-C to stop")
}

func renderDevSummary(w io.Writer, s *DevSummary) {
	fmt.Fprintf(w, "project: %s (%s)\n", s.Project, s.Directory)
	fmt.Fprintf(w, "context: %s (%s)\n", s.Context, s.Address)
	fmt.Fprintf(w, "dashboard: %s\n", s.DashboardURL)
	fmt.Fprintf(w, "state: %s\n", s.StateDir)
	fmt.Fprintf(w, "logs: daemon=%s worker=%s\n", s.Logs.Daemon, s.Logs.Worker)
	labels := "(none)"
	if len(s.Worker.Labels) > 0 {
		labels = strings.Join(s.Worker.Labels, ",")
	}
	fmt.Fprintf(w, "worker: %s labels=%s\n", s.Worker.Name, labels)
	fmt.Fprintf(w, "bootstrap: published=%d skipped=%d createdRepos=%d\n",
		len(s.Bootstrap.Published), len(s.Bootstrap.Skipped), len(s.Bootstrap.CreatedRepos))
	for _, p := range s.Bootstrap.Published {
		fmt.Fprintf(w, "  published %s@%s commit %s\n", p.Repo, p.Branch, p.Commit)
	}
	for _, k := range s.Bootstrap.Skipped {
		fmt.Fprintf(w, "  skipped %s@%s: %s\n", k.Repo, k.Branch, k.Reason)
	}
	if s.Applied.NoChanges {
		_, _ = fmt.Fprintln(w, "applied: no changes")
	} else {
		fmt.Fprintf(w, "applied: transaction %s createdRepos=%d createdPipelines=%d updatedPipelines=%d\n",
			s.Applied.TransactionID, len(s.Applied.CreatedRepos), len(s.Applied.CreatedPipelines), len(s.Applied.UpdatedPipelines))
	}
	jobLine := fmt.Sprintf("job: %s %s", s.Job.Pipeline, s.Job.State)
	if s.Job.ID != "" {
		jobLine = fmt.Sprintf("job: %s %s %s", s.Job.ID, s.Job.Pipeline, s.Job.State)
	}
	if s.Job.OutputCommit != "" {
		jobLine += " output=" + s.Job.OutputCommit
	}
	if s.Job.Reason != "" {
		jobLine += " reason=" + s.Job.Reason
	}
	_, _ = fmt.Fprintln(w, jobLine)
	fmt.Fprintf(w, "cleanup: daemonStopped=%t workerStopped=%t stateRemoved=%t\n",
		s.Cleanup.DaemonStopped, s.Cleanup.WorkerStopped, s.Cleanup.StateRemoved)
}
