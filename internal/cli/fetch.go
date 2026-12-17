package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

// newFetchCmd is `sandman fetch <job-id>:/path --output <path>`: stream a
// captured artifact into a local file, verifying its manifest size and
// SHA-256 digest before atomically publishing the target. Pipeline output
// shortcuts resolve the latest successful job's output commit (or a named
// pipeline job's output commit) so callers need not look up job IDs first.
// FetchMetadata is the stable JSON document emitted by `sandman fetch --json`
// after an artifact is streamed, verified, and published. It describes the
// local result and the manifest identity it was verified against.
type FetchMetadata struct {
	SchemaVersion         int    `json:"schemaVersion"`
	RequestedRef          string `json:"requestedRef"`
	Ref                   string `json:"ref"`
	Path                  string `json:"path"`
	Output                string `json:"output"`
	Size                  int64  `json:"size"`
	Digest                string `json:"digest"`
	ContentType           string `json:"contentType,omitempty"`
	Verified              bool   `json:"verified"`
	JobID                 string `json:"jobId,omitempty"`
	Pipeline              string `json:"pipeline,omitempty"`
	OutputCommit          string `json:"outputCommit,omitempty"`
	ManifestSchemaVersion int    `json:"manifestSchemaVersion"`
}

func newFetchCmd() *cobra.Command {
	var output string
	var overwrite, force, asJSON bool
	cmd := &cobra.Command{
		Use:   "fetch <job-id>:/path --output <path>",
		Short: "fetch a captured job artifact securely to a local file",
		Long: `Fetch one captured artifact from a job's durable artifact store.

  sandman fetch <job-id>:/dir/report.csv --output report.csv
  sandman fetch <output-commit>:/dir/report.csv --output report.csv
  sandman fetch <pipeline>:/dir/report.csv --output report.csv
  sandman fetch <pipeline>@latest:/dir/report.csv --output report.csv
  sandman fetch pipeline:<pipeline>:/dir/report.csv --output report.csv

The path after ':' is artifact-relative; one leading '/' is the syntax
separator and the remainder is validated as a strict relative path
(traversal, absolute spellings, empty segments and backslashes are
rejected). The artifact is streamed to a temporary file in the target's
directory and verified against the manifest's size and SHA-256 digest;
only then is it named at --output, so a failed or partial fetch never
leaves a corrupt target file. An existing target file is refused unless
--overwrite is given, in which case the verified temp file replaces it
atomically.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			ref, rawPath, err := parseArtifactFetchRef(args[0])
			if err != nil {
				abortProduct(c, asJSON, ErrorCodeUsage, 2, 0, "fetch: "+err.Error())
				return
			}
			clean, err := normalizeFetchArtifactPath(rawPath)
			if err != nil {
				abortProduct(c, asJSON, ErrorCodeUsage, 2, 0, "fetch: "+err.Error())
				return
			}
			if output == "" {
				abortProduct(c, asJSON, ErrorCodeUsage, 2, 0, "fetch: --output is required")
				return
			}
			cclient := cliClient()
			resolved, err := resolveArtifactFetchRef(cclient, ref)
			if err != nil {
				abortProductErr(c, "fetch", err, "", asJSON)
				return
			}
			meta, err := fetchArtifactVerified(cclient, resolved, clean, output, overwrite || force)
			if err != nil {
				abortProductErr(c, "fetch", err, "", asJSON)
				return
			}
			meta.RequestedRef = args[0]
			if asJSON {
				if err := writeVersionedJSON(c.OutOrStdout(), FetchMetadataSchemaVersion, meta); err != nil {
					abortProduct(c, asJSON, ErrorCodeOperation, 1, 0, "fetch: encode JSON metadata: "+err.Error())
					return
				}
				return
			}
			fmt.Fprintf(c.OutOrStdout(), "wrote %s (%s)\n", output, HumanSize(uint64(meta.Size)))
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "target file path (required)")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "replace an existing target file atomically")
	cmd.Flags().BoolVar(&force, "force", false, "alias for --overwrite")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit fetched artifact metadata as stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

// parseArtifactFetchRef splits "<ref>:<path>"; the explicit
// "pipeline:<name>:<path>" form is recognized before the ordinary split.
func parseArtifactFetchRef(raw string) (ref, path string, err error) {
	if raw == "" {
		return "", "", fmt.Errorf("expected <job-id>:/path")
	}
	if strings.HasPrefix(raw, "pipeline:") {
		rest := strings.TrimPrefix(raw, "pipeline:")
		i := strings.IndexByte(rest, ':')
		if i <= 0 {
			return "", "", fmt.Errorf("expected <pipeline>:<path>")
		}
		return "pipeline:" + rest[:i], rest[i+1:], nil
	}
	i := strings.IndexByte(raw, ':')
	if i < 0 {
		return "", "", fmt.Errorf("invalid artifact reference %q: expected <job-id>:/path", raw)
	}
	ref, path = raw[:i], raw[i+1:]
	if ref == "" {
		return "", "", fmt.Errorf("invalid artifact reference %q: job id is empty", raw)
	}
	if path == "" {
		return "", "", fmt.Errorf("invalid artifact reference %q: artifact path is empty", raw)
	}
	return ref, path, nil
}

// normalizeFetchArtifactPath treats one leading slash after the colon as
// the reference separator, then applies the strict relative-path rule.
// Any further leading slash is an absolute-path spelling and is refused.
func normalizeFetchArtifactPath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("artifact path is empty")
	}
	raw = strings.TrimPrefix(raw, "/")
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("artifact path must be relative to the job root")
	}
	return client.ValidateArtifactPath(raw)
}

func validateFetchRefName(ref string) error {
	if ref == "" {
		return fmt.Errorf("job or pipeline reference is empty")
	}
	if ref == "." || ref == ".." || strings.HasPrefix(ref, ".") || strings.ContainsAny(ref, "/\\\x00") {
		return fmt.Errorf("invalid job or pipeline reference %q", ref)
	}
	return nil
}

func isClientNotFound(err error) bool {
	var ce *client.Error
	return errors.As(err, &ce) && ce.Status == http.StatusNotFound
}

// resolveArtifactFetchRef maps a fetch reference to the job id or output
// commit the artifact endpoint accepts. A plain pipeline name (or the
// explicit pipeline:/@/@latest forms) resolves the latest successful
// job's output commit; a job id or output commit is used directly.
func resolveArtifactFetchRef(c *client.Client, ref string) (string, error) {
	if strings.HasPrefix(ref, "pipeline:") {
		name := strings.TrimPrefix(ref, "pipeline:")
		return resolveLatestPipelineOutput(c, name)
	}
	if strings.HasPrefix(ref, "@") {
		name := strings.TrimPrefix(ref, "@")
		return resolveLatestPipelineOutput(c, name)
	}
	if i := strings.IndexByte(ref, '@'); i > 0 {
		name, selector := ref[:i], ref[i+1:]
		if err := validateFetchRefName(name); err != nil {
			return "", err
		}
		if selector == "" || selector == "latest" {
			return resolveLatestPipelineOutput(c, name)
		}
		if err := validateFetchRefName(selector); err != nil {
			return "", err
		}
		job, err := c.InspectJob(selector)
		if err != nil {
			return "", fmt.Errorf("resolve pipeline %q job %q: %w", name, selector, err)
		}
		if job.Pipeline != name {
			return "", fmt.Errorf("job %q belongs to pipeline %q, not %q", selector, job.Pipeline, name)
		}
		if job.OutputCommit == "" {
			return "", fmt.Errorf("job %q has no output commit", selector)
		}
		return job.OutputCommit, nil
	}
	if err := validateFetchRefName(ref); err != nil {
		return "", err
	}
	if _, err := c.InspectJob(ref); err == nil {
		return ref, nil
	} else if !isClientNotFound(err) {
		return "", err
	}
	out, err := resolveLatestPipelineOutput(c, ref)
	if err != nil {
		return "", fmt.Errorf("job or pipeline %q not found: %v", ref, err)
	}
	return out, nil
}

// resolveLatestPipelineOutput resolves a pipeline's newest successful job
// to the output commit it produced.
func resolveLatestPipelineOutput(c *client.Client, name string) (string, error) {
	if err := validateFetchRefName(name); err != nil {
		return "", err
	}
	jobs, err := c.ListJobsFiltered(client.JobFilter{
		Pipeline: name,
		States:   []string{"success"},
	})
	if err != nil {
		return "", err
	}
	var best *client.Job
	for i := range jobs {
		j := jobs[i]
		if j.OutputCommit == "" {
			continue
		}
		if best == nil || artifactJobNewer(j, *best) {
			copy := j
			best = &copy
		}
	}
	if best == nil {
		return "", fmt.Errorf("pipeline %q has no successful job with an output commit", name)
	}
	return best.OutputCommit, nil
}

func artifactJobNewer(a, b client.Job) bool {
	if a.Started != b.Started {
		return a.Started > b.Started
	}
	if a.Finished != b.Finished {
		return a.Finished > b.Finished
	}
	return a.ID > b.ID
}

// artifactSink streams bytes to the temp file while hashing them and
// refusing any payload larger than the manifest's declared size.
type artifactSink struct {
	w     io.Writer
	h     hash.Hash
	n     int64
	limit int64
}

func (s *artifactSink) Write(p []byte) (int, error) {
	if s.limit >= 0 && s.n+int64(len(p)) > s.limit {
		return 0, fmt.Errorf("artifact size exceeds the manifest size %d", s.limit)
	}
	n, err := s.w.Write(p)
	if n > 0 {
		_, _ = s.h.Write(p[:n])
		s.n += int64(n)
	}
	return n, err
}

func fetchMetadataFromManifest(ref, path, output string, manifest client.JobArtifacts, artifact *client.JobArtifact) FetchMetadata {
	return FetchMetadata{
		SchemaVersion:         FetchMetadataSchemaVersion,
		Ref:                   ref,
		Path:                  path,
		Output:                output,
		Size:                  artifact.Size,
		Digest:                artifact.Digest,
		ContentType:           artifact.ContentType,
		Verified:              true,
		JobID:                 manifest.JobID,
		Pipeline:              manifest.Pipeline,
		OutputCommit:          manifest.OutputCommit,
		ManifestSchemaVersion: manifest.SchemaVersion,
	}
}

// fetchArtifactVerified fetches one artifact by job/commit reference and
// relative path, verifies size and SHA-256 against the manifest, and
// publishes it atomically at output.
func fetchArtifactVerified(c *client.Client, ref, path, output string, overwrite bool) (FetchMetadata, error) {
	clean, err := client.ValidateArtifactPath(path)
	if err != nil {
		return FetchMetadata{}, err
	}
	manifest, err := c.ListJobArtifacts(ref)
	if err != nil {
		return FetchMetadata{}, err
	}
	var artifact *client.JobArtifact
	for i := range manifest.Artifacts {
		if manifest.Artifacts[i].Path == clean {
			a := manifest.Artifacts[i]
			artifact = &a
			break
		}
	}
	if artifact == nil {
		return FetchMetadata{}, fmt.Errorf("artifact %q not found in job %s", clean, ref)
	}
	if artifact.Availability == client.ArtifactAvailabilityUnavailable {
		reason := artifact.AvailabilityReason
		if reason == "" {
			reason = "content is no longer stored (expired or removed)"
		}
		return FetchMetadata{}, fmt.Errorf("artifact %q is unavailable: %s", clean, reason)
	}
	if !client.ValidArtifactDigest(artifact.Digest) {
		return FetchMetadata{}, fmt.Errorf("artifact %q manifest digest is invalid", clean)
	}
	if artifact.Size < 0 {
		return FetchMetadata{}, fmt.Errorf("artifact %q manifest size is invalid", clean)
	}

	if _, err := os.Lstat(output); err == nil {
		if st, serr := os.Stat(output); serr == nil && st.IsDir() {
			return FetchMetadata{}, fmt.Errorf("output path %q is a directory", output)
		}
		if !overwrite {
			return FetchMetadata{}, fmt.Errorf("output file %q already exists (use --overwrite to replace it)", output)
		}
	} else if !os.IsNotExist(err) {
		return FetchMetadata{}, fmt.Errorf("check output path %q: %w", output, err)
	}

	dir := filepath.Dir(output)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return FetchMetadata{}, fmt.Errorf("create output directory for %q: %w", output, err)
	}
	tmp, err := os.CreateTemp(dir, ".sandman-fetch-*.tmp")
	if err != nil {
		return FetchMetadata{}, fmt.Errorf("create temporary file for %q: %w", output, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmpName)
		}
	}()

	sink := &artifactSink{w: tmp, h: sha256.New(), limit: artifact.Size}
	fetched, err := c.FetchJobArtifactTo(sink, ref, clean, 0)
	if err != nil {
		_ = tmp.Close()
		return FetchMetadata{}, fmt.Errorf("fetch artifact %q: %w", clean, err)
	}
	if fetched.Digest != "" && !strings.EqualFold(fetched.Digest, artifact.Digest) {
		_ = tmp.Close()
		return FetchMetadata{}, fmt.Errorf("artifact %q failed verification: server digest does not match the manifest digest", clean)
	}
	if fetched.Size >= 0 && fetched.Size != artifact.Size {
		_ = tmp.Close()
		return FetchMetadata{}, fmt.Errorf("artifact %q failed verification: size %d does not match the manifest size %d", clean, fetched.Size, artifact.Size)
	}
	if sink.n != artifact.Size {
		_ = tmp.Close()
		return FetchMetadata{}, fmt.Errorf("artifact %q failed verification: size %d does not match the manifest size %d", clean, sink.n, artifact.Size)
	}
	gotDigest := hex.EncodeToString(sink.h.Sum(nil))
	if !strings.EqualFold(gotDigest, artifact.Digest) {
		_ = tmp.Close()
		return FetchMetadata{}, fmt.Errorf("artifact %q failed verification: digest %s does not match the manifest digest %s", clean, gotDigest, artifact.Digest)
	}
	if err := tmp.Close(); err != nil {
		return FetchMetadata{}, fmt.Errorf("close temporary file for %q: %w", output, err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return FetchMetadata{}, fmt.Errorf("set permissions on temporary file for %q: %w", output, err)
	}

	if overwrite {
		if err := os.Rename(tmpName, output); err != nil {
			return FetchMetadata{}, fmt.Errorf("publish artifact to %q: %w", output, err)
		}
		cleanup = false
		return fetchMetadataFromManifest(ref, clean, output, manifest, artifact), nil
	}
	// Link is an atomic no-clobber publish on the same filesystem. If the
	// filesystem does not support hard links, fall back to a re-checked
	// rename so an existing target is still refused.
	if err := os.Link(tmpName, output); err != nil {
		if errors.Is(err, os.ErrExist) {
			return FetchMetadata{}, fmt.Errorf("output file %q already exists (use --overwrite to replace it)", output)
		}
		if _, statErr := os.Lstat(output); statErr == nil {
			return FetchMetadata{}, fmt.Errorf("output file %q already exists (use --overwrite to replace it)", output)
		}
		if rerr := os.Rename(tmpName, output); rerr != nil {
			return FetchMetadata{}, fmt.Errorf("publish artifact to %q: %w", output, rerr)
		}
	} else {
		os.Remove(tmpName)
	}
	cleanup = false
	return fetchMetadataFromManifest(ref, clean, output, manifest, artifact), nil
}
