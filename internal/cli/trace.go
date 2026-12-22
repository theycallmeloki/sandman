package cli

// File-level provenance trace: `sandman trace <repo>@<revision>:<path>`
// resolves one output path to its producing datum, job, exact input
// files/hashes, pipeline spec/version, worker, bounded logs, and earlier
// same-repository versions. Read-only over GET /api/v1/datasets/trace. See
// docs/guides/trace.md.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

const (
	cliTraceDefaultLogsLimit     = 100
	cliTraceDefaultVersionsLimit = 50
)

func normalizeTracePathArg(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("path is empty")
	}
	if strings.ContainsAny(raw, "\x00\\") {
		return "", fmt.Errorf("invalid path %q: contains an unsupported character", raw)
	}
	p := strings.TrimPrefix(raw, "/")
	if p == "" {
		return "", fmt.Errorf("path is empty")
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("invalid path %q: path must be relative", raw)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid path %q: %q segment is not allowed", raw, seg)
		}
	}
	return p, nil
}

// parseTraceArg parses `<repo>@<revision>:<path>`. A leading slash on the
// path is accepted as the separator; traversal and empty segments are
// refused before any request is issued.
func parseTraceArg(raw string) (repo, ref, path string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", fmt.Errorf("trace reference is empty (use <repo>@<revision>:<path>)")
	}
	at := strings.IndexByte(s, '@')
	if at < 0 {
		return "", "", "", fmt.Errorf("invalid trace reference %q: expected <repo>@<revision>:<path>", raw)
	}
	repo = strings.TrimSpace(s[:at])
	if repo == "" {
		return "", "", "", fmt.Errorf("invalid trace reference %q: repository before @ is empty", raw)
	}
	rest := s[at+1:]
	colon := strings.IndexByte(rest, ':')
	if colon < 0 {
		return "", "", "", fmt.Errorf("invalid trace reference %q: missing :<path>", raw)
	}
	ref = strings.TrimSpace(rest[:colon])
	if ref == "" {
		return "", "", "", fmt.Errorf("invalid trace reference %q: revision after @ is empty", raw)
	}
	if strings.Contains(ref, "@") {
		return "", "", "", fmt.Errorf("%q must name exactly one repo@revision before :<path>", raw)
	}
	path, err = normalizeTracePathArg(rest[colon+1:])
	if err != nil {
		return "", "", "", err
	}
	return repo, ref, path, nil
}

func newTraceCmd() *cobra.Command {
	var asJSON bool
	var logsLimit, versionsLimit int
	cmd := &cobra.Command{
		Use:   "trace <repo>@<revision>:<path>",
		Short: "trace one dataset file to its datum, job, inputs, worker, logs, and earlier versions",
		Long: `Resolve one output path at a dataset revision to its producing datum,
job, exact input files/hashes, pipeline spec/version, execution worker,
bounded logs, and earlier same-repository versions of the path.

The reference is <repo>@<revision>:<path>, where revision resolves as a
commit id, branch head, or tag and path is relative to the revision tree.
When several datum results contributed to the path, all contributors are
listed in datumCandidates (sorted by datum id), the lowest datum id is
selected deterministically, and ambiguous=true. Missing evidence is never
fabricated: gaps carry explicit codes such as missing_artifact,
artifact_mismatch, logs_expired, missing_manifest, missing_revision,
missing_producer_job, missing_input_commit, missing_worker,
missing_input_bindings, logs_unavailable, and trace_truncated.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if logsLimit < 0 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("trace: --logs-limit must not be negative"), false)
				}
				if versionsLimit < 0 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("trace: --versions-limit must not be negative"), false)
				}
				repo, ref, path, err := parseTraceArg(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("trace: %w", err), false)
				}
				res, err := cliClient().DatasetTrace(client.TraceQuery{
					Repo: repo, Ref: ref, Path: path,
					LogsLimit: logsLimit, VersionsLimit: versionsLimit,
				})
				if err != nil {
					return fmt.Errorf("trace: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.TraceSchemaVersion, res)
				}
				printDatasetTrace(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON trace document")
	cmd.Flags().IntVar(&logsLimit, "logs-limit", cliTraceDefaultLogsLimit, "maximum job log lines to include (0 uses the server default; capped at 1000)")
	cmd.Flags().IntVar(&versionsLimit, "versions-limit", cliTraceDefaultVersionsLimit, "maximum earlier versions to list (0 uses the server default; capped at 1000)")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func printDatasetTrace(w io.Writer, r client.DatasetTrace) {
	var b strings.Builder
	fmt.Fprintf(&b, "trace: %s path=%s\n", cliRevisionLabel(r.Revision), r.Path)
	fmt.Fprintf(&b, "complete: %t truncated: %t origin: %s ambiguous: %t\n", r.Complete, r.Truncated, r.Origin, r.Ambiguous)
	if r.Artifact == nil {
		fmt.Fprintf(&b, "%s\n", "artifact: (none)")
	} else {
		fmt.Fprintf(&b, "artifact: path=%s size=%d hash=%s present=%t\n", r.Artifact.Path, r.Artifact.Size, r.Artifact.Hash, r.Artifact.Present)
	}
	if r.Datum == nil {
		fmt.Fprintf(&b, "%s\n", "datum: (none)")
	} else {
		d := r.Datum
		fmt.Fprintf(&b, "datum: %s outcome=%s inputHash=%s outputCommit=%s tries=%d\n",
			d.DatumID, d.Outcome, d.InputHash, d.OutputCommit, d.Tries)
		for _, f := range d.InputFiles {
			fmt.Fprintf(&b, "  datum input %s size=%d hash=%s\n", f.Path, f.Size, f.Hash)
		}
		for _, f := range d.OutputFiles {
			fmt.Fprintf(&b, "  datum output %s size=%d hash=%s\n", f.Path, f.Size, f.Hash)
		}
		if d.CarriedFromJob != "" {
			fmt.Fprintf(&b, "  carried from job=%s commit=%s\n", d.CarriedFromJob, d.CarriedFromOutputCommit)
		}
	}
	if len(r.DatumCandidates) > 0 {
		fmt.Fprintf(&b, "datum candidates: %d\n", len(r.DatumCandidates))
		for _, c := range r.DatumCandidates {
			fmt.Fprintf(&b, "  - %s outcome=%s selected=%t outputCommit=%s size=%d hash=%s\n",
				c.DatumID, c.Outcome, c.Selected, c.OutputCommit, c.Size, c.Hash)
		}
		if r.DatumCandidatesTruncated {
			fmt.Fprintf(&b, "  datum candidates truncated: showing %d\n", len(r.DatumCandidates))
		}
	}
	if r.Job == nil {
		fmt.Fprintf(&b, "%s\n", "job: (none)")
	} else {
		j := r.Job
		fmt.Fprintf(&b, "job: id=%s pipeline=%s version=%d versionRef=%s specCommit=%s state=%s outputCommit=%s\n",
			j.ID, j.Pipeline, j.PipelineVersion, j.PipelineVersionRef, j.SpecCommit, j.State, j.OutputCommit)
		digest := ""
		if j.ImageDigest != nil {
			digest = *j.ImageDigest
		}
		fmt.Fprintf(&b, "  worker: identity=%s kind=%s labels=%s image=%s imageDigest=%s\n",
			j.Worker, j.WorkerKind, explainList(j.WorkerLabels), j.Image, digest)
		fmt.Fprintf(&b, "  inputCommits: %s\n", explainList(j.InputCommits))
		if j.Manifest == nil {
			fmt.Fprintf(&b, "%s\n", "  manifest: missing")
		} else {
			fmt.Fprintf(&b, "  manifest: id=%s schemaVersion=%d transformHash=%s datumResults=%d\n",
				j.Manifest.ID, j.Manifest.SchemaVersion, j.Manifest.TransformHash, len(j.Manifest.DatumResults))
		}
	}
	if r.Pipeline != nil {
		p := r.Pipeline
		fmt.Fprintf(&b, "pipeline: name=%s version=%d versionRef=%s specCommit=%s outputBranch=%s placement=%s archived=%t\n",
			p.Name, p.Version, p.VersionRef, p.SpecCommit, p.OutputBranch, p.Placement, p.Archived)
		if p.Transform != nil {
			fmt.Fprintf(&b, "  transform: image=%s hash=%s cmd=%s env=%s secrets=%s\n",
				p.Transform.Image, p.Transform.Hash, explainList(p.Transform.Cmd),
				explainList(p.Transform.EnvNames), explainList(p.Transform.SecretNames))
		}
	}
	if r.Worker != nil {
		w := r.Worker
		digest := ""
		if w.ImageDigest != nil {
			digest = *w.ImageDigest
		}
		fmt.Fprintf(&b, "worker: identity=%s kind=%s labels=%s image=%s imageDigest=%s\n",
			w.Identity, w.Kind, explainList(w.Labels), w.Image, digest)
	}
	if len(r.Inputs) == 0 {
		fmt.Fprintf(&b, "%s\n", "inputs: (none)")
	} else {
		fmt.Fprintf(&b, "inputs: %d\n", len(r.Inputs))
		for _, in := range r.Inputs {
			fmt.Fprintf(&b, "  - key=%s name=%s repo=%s@%s path=%v commit=%s present=%t files=%d\n",
				in.Key, in.Name, in.Repo, in.Branch, in.Path, in.Commit, in.Present, in.FileCount)
			for _, f := range in.Files {
				fmt.Fprintf(&b, "    file %s size=%d hash=%s\n", f.Path, f.Size, f.Hash)
			}
			if in.FilesTruncated {
				fmt.Fprintf(&b, "    files truncated: showing %d of %d\n", len(in.Files), in.FileCount)
			}
		}
	}
	fmt.Fprintf(&b, "logs: job=%s state=%s available=%t files=%d bytes=%d lines=%d limit=%d truncated=%t reason=%s\n",
		r.Logs.JobID, r.Logs.State, r.Logs.Available, r.Logs.FileCount, r.Logs.Bytes,
		len(r.Logs.Lines), r.Logs.Limit, r.Logs.Truncated, r.Logs.Reason)
	for _, line := range r.Logs.Lines {
		fmt.Fprintf(&b, "  | %s\n", line)
	}
	fmt.Fprintf(&b, "earlier versions: %d\n", len(r.EarlierVersions))
	for _, v := range r.EarlierVersions {
		fmt.Fprintf(&b, "  - commit=%s repo=%s branch=%s size=%d hash=%s created=%s\n",
			v.Commit, v.Repo, v.Branch, v.Size, v.Hash, v.CreatedAt)
	}
	if r.EarlierVersionsTruncated {
		fmt.Fprintf(&b, "%s\n", "earlier versions truncated")
	}
	if len(r.Gaps) > 0 {
		fmt.Fprintf(&b, "gaps: %d\n", len(r.Gaps))
		for _, g := range r.Gaps {
			fmt.Fprintf(&b, "  - %s %s: %s\n", g.Code, g.Subject, g.Message)
		}
	}
	_, _ = io.WriteString(w, redactText(b.String()))
}
