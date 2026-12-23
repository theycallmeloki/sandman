package main

// Quality gate enforcement: effective quarantine policy resolution, durable
// quarantine commit publication (never onto a pipeline's production output
// branch), quality failure reason/evidence formatting, and conversions
// between the internal quality report and the client wire models.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sandman/client"
	"sandman/internal/project"
	"sandman/internal/quality"
	"sandman/internal/store"
)

const (
	// defaultQuarantineRepository is the runtime destination when a quality
	// block omits quarantine.repository. The repository is created on demand
	// by the store when the first quarantined revision is committed.
	defaultQuarantineRepository = "quarantine"
	// maxQualityReasonLength bounds the human/JSON failure reason derived
	// from failed check evidence.
	maxQualityReasonLength = quality.MaxReasonLength
)

// effectiveQualityQuarantine is the resolved quarantine policy for one job.
type effectiveQualityQuarantine struct {
	Enabled    bool
	Policy     string // quarantine | fail | disabled
	Repository string
	Branch     string
	PathPrefix string
	Historical bool
}

// resolveQualityQuarantine resolves a pipeline quality declaration's
// quarantine block to its effective values:
//
//   - omitted block -> enabled=true, onFailure=quarantine
//   - enabled=false -> policy "disabled": the output is rejected without
//     preserving a quarantine copy
//   - onFailure=fail -> policy "fail": rejected without a quarantine copy
//   - repository defaults to "quarantine" (with a fallback when the pipeline
//     itself is named "quarantine", so production output is never targeted)
//   - branch defaults to the default branch ("master")
//   - pathPrefix defaults to ".quarantine"
//   - historical jobs (replay/backfill) isolate the quarantine branch by job
//     id so live quarantine state is never overwritten
func resolveQualityQuarantine(q *project.Quality, pl pipelineRec, rec *jobRec) effectiveQualityQuarantine {
	plan := effectiveQualityQuarantine{
		Enabled:    project.QualityDefaultQuarantineEnabled,
		Policy:     project.QualityOnFailureQuarantine,
		Repository: defaultQuarantineRepository,
		Branch:     defaultBranch,
		PathPrefix: project.QualityDefaultQuarantinePathPrefix,
	}
	if q != nil && q.Quarantine != nil {
		if q.Quarantine.Enabled != nil {
			plan.Enabled = *q.Quarantine.Enabled
		}
		if q.Quarantine.OnFailure != "" {
			plan.Policy = q.Quarantine.OnFailure
		}
		if q.Quarantine.Repository != "" {
			plan.Repository = q.Quarantine.Repository
		}
		if q.Quarantine.Branch != "" {
			plan.Branch = q.Quarantine.Branch
		}
		if q.Quarantine.PathPrefix != "" {
			plan.PathPrefix = q.Quarantine.PathPrefix
		}
	}
	explicitRepo := q != nil && q.Quarantine != nil && q.Quarantine.Repository != ""
	if !explicitRepo && plan.Repository == pl.Pipeline.Name {
		// The default destination must never resolve to the pipeline's own
		// production output repository. An explicit same-repo declaration is
		// rejected by project validation (and fails closed at runtime); this
		// guard covers the default name for a pipeline literally named
		// "quarantine".
		plan.Repository = pl.Pipeline.Name + "-quarantine"
	}
	if rec != nil && jobIsHistoricalRec(rec) || (rec != nil && rec.SideEffects != nil && rec.SideEffects.Historical) {
		plan.Historical = true
	}
	// Sandman branch refs are single path components (the store rejects
	// slashes); a git-style quarantine branch such as "quarantine/out" is
	// normalized to a single safe component ("quarantine-out") and the
	// evidence records the actual committed branch.
	plan.Branch = storeSafeQualityBranch(plan.Branch)
	if !plan.Enabled {
		plan.Policy = client.QualityPolicyDisabled
	} else if plan.Policy != project.QualityOnFailureQuarantine {
		plan.Policy = client.QualityPolicyFail
	}
	if plan.Historical {
		plan.Branch = isolateQualityBranch(plan.Branch, recID(rec))
	}
	return plan
}

// storeSafeQualityBranch maps a declared quarantine branch to the single
// ref component the store can publish. Hyphens replace path separators; an
// empty or dotted result falls back to the default branch.
func storeSafeQualityBranch(branch string) string {
	b := strings.TrimSpace(branch)
	if b == "" {
		return defaultBranch
	}
	b = strings.ReplaceAll(b, "/", "-")
	b = strings.ReplaceAll(b, `\`, "-")
	if b == "" || b == "." || b == ".." {
		return defaultBranch
	}
	return b
}

func recID(rec *jobRec) string {
	if rec == nil || rec.ID == "" {
		return "historical"
	}
	return rec.ID
}

// isolateQualityBranch appends a sanitized job-id component to a historical
// job's quarantine branch (hyphen-separated, a single store-safe ref
// component) so replay/backfill runs never move the live quarantine branch
// head.
func isolateQualityBranch(base, jobID string) string {
	base = storeSafeQualityBranch(base)
	comp := sanitizeQualityBranchComponent(jobID)
	if comp == "" {
		comp = "historical"
	}
	out := base + "-" + comp
	if len(out) > project.MaxQuarantineBranchLength {
		// Preserve a deterministic suffix within the branch-length limit.
		keep := project.MaxQuarantineBranchLength - len(comp) - 1
		if keep < 1 {
			out = comp[len(comp)-project.MaxQuarantineBranchLength:]
		} else {
			out = base[:keep] + "-" + comp
		}
	}
	return out
}

func sanitizeQualityBranchComponent(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "./")
}

func (p effectiveQualityQuarantine) evidence() *quality.QuarantineEvidence {
	return &quality.QuarantineEvidence{
		Enabled:    p.Enabled,
		Policy:     p.Policy,
		Repository: p.Repository,
		Branch:     p.Branch,
		PathPrefix: p.PathPrefix,
		Historical: p.Historical,
	}
}

// validateQuarantineTarget rejects tampered persisted declarations before any
// write: the destination repository must be a safe repository name, must not
// be the pipeline's own output repository, and the prefix must be a safe
// relative literal path. A failure here is a quarantine write failure (the
// job fails closed and production output is never published).
func validateQuarantineTarget(pl pipelineRec, dest effectiveQualityQuarantine) error {
	if !store.ValidName(dest.Repository) {
		return fmt.Errorf("invalid quarantine repository %q", dest.Repository)
	}
	if dest.Repository == pl.Pipeline.Name {
		return fmt.Errorf("quarantine repository %q is the pipeline's own output repository", dest.Repository)
	}
	if strings.TrimSpace(dest.Branch) == "" {
		return errors.New("empty quarantine branch")
	}
	for _, r := range dest.Branch {
		if r < 0x20 || r == 0x7f || r == ' ' {
			return fmt.Errorf("invalid quarantine branch %q", dest.Branch)
		}
	}
	if dest.PathPrefix == "" || strings.HasPrefix(dest.PathPrefix, "/") || strings.Contains(dest.PathPrefix, `\`) ||
		strings.ContainsAny(dest.PathPrefix, "*?[]") {
		return fmt.Errorf("invalid quarantine pathPrefix %q", dest.PathPrefix)
	}
	for _, comp := range strings.Split(dest.PathPrefix, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("invalid quarantine pathPrefix %q", dest.PathPrefix)
		}
	}
	return nil
}

// writeQuarantineCommit copies the job's staged output directory into a
// dedicated quarantine repository/branch under pathPrefix. The publication
// suppresses downstream notification and never touches the pipeline's
// production output branch. A failed write leaves no finished quarantine
// revision and returns the error; the caller rejects the job.
func (d *daemon) writeQuarantineCommit(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string, dest effectiveQualityQuarantine) (client.Commit, error) {
	if d == nil || d.store == nil {
		return client.Commit{}, errors.New("quarantine store unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return client.Commit{}, fmt.Errorf("quarantine cancelled: %w", err)
	}
	if err := validateQuarantineTarget(pl, dest); err != nil {
		return client.Commit{}, err
	}
	if strings.TrimSpace(outDir) == "" {
		return client.Commit{}, errors.New("quarantine source output directory is empty")
	}
	if info, err := os.Stat(outDir); err != nil {
		return client.Commit{}, fmt.Errorf("quarantine source output: %w", err)
	} else if !info.IsDir() {
		return client.Commit{}, fmt.Errorf("quarantine source %q is not a directory", outDir)
	}
	desc := fmt.Sprintf("quarantine %s job %s", pl.Pipeline.Name, recID(rec))
	prefix := strings.TrimRight(dest.PathPrefix, "/")
	cm, err := d.publishCommit(&commitPublication{
		Repo:        dest.Repository,
		Branch:      dest.Branch,
		Description: desc,
		Notify:      false,
		Linear:      true,
		LockRepo:    true,
		Write: func(commitID string) error {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("quarantine cancelled: %w", err)
			}
			return store.WalkFiles(outDir, nil, func(rel string, data []byte) error {
				if err := ctx.Err(); err != nil {
					return fmt.Errorf("quarantine cancelled: %w", err)
				}
				dst := prefix + "/" + rel
				if err := d.store.OverwriteFile(commitID, dst, data); err != nil {
					return fmt.Errorf("write %s: %w", dst, err)
				}
				return nil
			})
		},
	})
	if err != nil {
		return cm, err
	}
	return cm, nil
}

// quarantinePartialOutput copies a partial failure's staged output to the
// quality block's resolved quarantine destination under the explicit
// partialOutput quarantine policy, independent of the gate-failure
// quarantine onFailure mode. It returns the durable commit and the
// normalized wire evidence; no production branch is touched.
func (d *daemon) quarantinePartialOutput(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string) (client.Commit, *client.QualityQuarantineEvidence, error) {
	q, err := decodePipelineQuality(pl.Pipeline.Quality)
	if err != nil {
		return client.Commit{}, nil, err
	}
	plan := resolveQualityQuarantine(q, pl, rec)
	plan.Enabled = true
	plan.Policy = project.QualityOnFailureQuarantine
	ev := qualityQuarantineEvidence(plan.evidence())
	ev.Attempted = true
	cm, err := d.writeQuarantineCommit(ctx, pl, rec, outDir, plan)
	if err != nil {
		ev.Error = err.Error()
		return client.Commit{}, ev, err
	}
	ev.Commit = cm.ID
	return cm, ev, nil
}

// qualityJobSummary converts a structured quality report to the compact wire
// summary persisted on the job and pipeline records.
func qualityJobSummary(rep quality.Report) *client.JobQuality {
	sum := &client.JobQuality{
		Passed:      rep.Passed,
		Quarantined: rep.Quarantined,
	}
	if rep.Quarantine != nil {
		sum.Policy = rep.Quarantine.Policy
		sum.Quarantine = qualityQuarantineEvidence(rep.Quarantine)
	}
	if len(rep.Checks) > 0 {
		failed := rep.FailedChecks()
		for _, fc := range failed {
			name := fc.Name
			if name == "" {
				name = "quality"
			}
			sum.FailedChecks = append(sum.FailedChecks, name)
		}
	}
	switch {
	case rep.Passed:
		sum.State = client.QualityStatePassed
	case rep.Quarantined:
		sum.State = client.QualityStateQuarantined
	case rep.Quarantine != nil && rep.Quarantine.Attempted && rep.Quarantine.Error != "":
		sum.State = client.QualityStateQuarantineFailed
	default:
		sum.State = client.QualityStateFailed
	}
	if !rep.Passed {
		sum.Reason = qualityFailureReason(rep, "")
	}
	return sum
}

func qualityQuarantineEvidence(ev *quality.QuarantineEvidence) *client.QualityQuarantineEvidence {
	if ev == nil {
		return nil
	}
	return &client.QualityQuarantineEvidence{
		Enabled:    ev.Enabled,
		Policy:     ev.Policy,
		Attempted:  ev.Attempted,
		Repository: ev.Repository,
		Branch:     ev.Branch,
		PathPrefix: ev.PathPrefix,
		Commit:     ev.Commit,
		Error:      ev.Error,
		Historical: ev.Historical,
	}
}

// qualityClientReport converts the durable internal report to the client
// wire report exposed by job inspection and the quality endpoint.
func qualityClientReport(rep quality.Report) client.QualityReport {
	out := client.QualityReport{
		SchemaVersion:   rep.SchemaVersion,
		JobID:           rep.JobID,
		Pipeline:        rep.Pipeline,
		OutputCommit:    rep.OutputCommit,
		Passed:          rep.Passed,
		Quarantined:     rep.Quarantined,
		Checks:          make([]client.QualityCheckResult, 0, len(rep.Checks)),
		Quarantine:      qualityQuarantineEvidence(rep.Quarantine),
		QualityContract: promotionQualityContract(rep.Contract),
		DatasetContract: qualityDatasetContractClient(rep.DatasetContract),
	}
	for _, c := range rep.Checks {
		cc := client.QualityCheckResult{
			Name:          c.Name,
			Type:          c.Type,
			Builtin:       c.Builtin,
			Kind:          c.Kind,
			ContractCheck: c.ContractCheck,
			Status:        c.Status,
			Passed:        c.Passed,
			Observed:      c.Observed,
			Limit:         c.Limit,
			Details:       c.Details,
			Reason:        c.Reason,
			Duration:      c.Duration,
			DurationMs:    c.DurationMs,
			ExitCode:      c.ExitCode,
			Timeout:       c.Timeout,
			Crashed:       c.Crashed,
			Logs:          c.Logs,
			LogsTruncated: c.LogsTruncated,
		}
		if c.Artifact != nil {
			cc.Artifact = &client.QualityArtifact{
				Path:      c.Artifact.Path,
				Size:      c.Artifact.Size,
				JSON:      c.Artifact.JSON,
				Text:      c.Artifact.Text,
				Truncated: c.Artifact.Truncated,
			}
		}
		out.Checks = append(out.Checks, cc)
	}
	return out
}

// qualityFailureReason builds the distinguishable terminal failure reason for
// a failed quality gate: whether the output was quarantined (and where), or
// rejected because quarantine was disabled, configured as fail, or failed to
// write, followed by the failed check names/reasons. extraErr appends a
// report/evaluation error when enforcement failed closed on evidence.
func qualityFailureReason(rep quality.Report, extraErr string) string {
	var b strings.Builder
	b.WriteString("quality gate failed")
	if !rep.Passed {
		if rep.Quarantined && rep.Quarantine != nil {
			fmt.Fprintf(&b, ": output quarantined at %s@%s:%s (commit %s)",
				rep.Quarantine.Repository, rep.Quarantine.Branch, rep.Quarantine.PathPrefix, rep.Quarantine.Commit)
		} else if rep.Quarantine != nil && rep.Quarantine.Error != "" {
			b.WriteString(": quarantine write failed: " + rep.Quarantine.Error)
		} else if rep.Quarantine != nil {
			switch rep.Quarantine.Policy {
			case client.QualityPolicyFail:
				b.WriteString(": policy fail (output rejected without quarantine)")
			case client.QualityPolicyDisabled:
				b.WriteString(": quarantine disabled (output rejected without quarantine)")
			}
		}
		if failed := rep.FailedChecks(); len(failed) > 0 {
			parts := make([]string, 0, len(failed))
			for _, c := range failed {
				name := c.Name
				if name == "" {
					name = "quality"
				}
				if c.Reason != "" {
					name += " (" + c.Reason + ")"
				}
				parts = append(parts, name)
			}
			b.WriteString(": failed checks: " + strings.Join(parts, "; "))
		}
	}
	if extraErr != "" {
		b.WriteString(": " + extraErr)
	}
	reason := b.String()
	if len(reason) > maxQualityReasonLength {
		reason = reason[:maxQualityReasonLength]
	}
	return reason
}

// cloneJobQuality deep-copies the compact quality summary so readers/index
// entries never share slices/pointers with the live job record.
func cloneJobQuality(q *client.JobQuality) *client.JobQuality {
	if q == nil {
		return nil
	}
	cp := *q
	cp.FailedChecks = append([]string(nil), q.FailedChecks...)
	if q.Quarantine != nil {
		qv := *q.Quarantine
		cp.Quarantine = &qv
	}
	return &cp
}

// attachJobQuality fills the wire quality report evidence on an inspected job
// when a durable sidecar exists. A missing or corrupt sidecar is explicit
// evidence unavailability (never reported as passed): the durable job
// summary keeps the terminal outcome and Quality.ReportAvailable becomes
// false with Quality.ReportError describing the problem.
func (d *daemon) attachJobQuality(info *client.Job, rec *jobRec) {
	if info == nil || rec == nil || rec.Quality == nil {
		return
	}
	q := *rec.Quality
	if q.Quarantine != nil {
		cp := *q.Quarantine
		q.Quarantine = &cp
	}
	q.FailedChecks = append([]string(nil), q.FailedChecks...)
	info.Quality = &q
	info.QualityReport = nil
	jobDir := d.jobDir(rec.ID)
	if _, err := os.Stat(filepath.Join(jobDir, quality.ReportFileName)); err != nil {
		q.ReportAvailable = false
		if os.IsNotExist(err) {
			q.ReportError = "quality report is missing"
		} else {
			q.ReportError = "quality report is unreadable: " + err.Error()
		}
		return
	}
	rep, err := quality.LoadReport(jobDir)
	if err != nil {
		q.ReportAvailable = false
		q.ReportError = "quality report is unreadable: " + err.Error()
		return
	}
	cr := qualityClientReport(rep)
	info.QualityReport = &cr
	q.ReportAvailable = true
	q.ReportError = ""
}

// zeroDatumInput adapts the daemon's pipeline/job/input view to the neutral
// zero-datum classification input owned by internal/quality.
func zeroDatumInput(pl pipelineRec, rec *jobRec, inputs *preparedJobInputs, report quality.Report, qualityDeclared bool, qerr error) quality.ZeroDatumInput {
	in := quality.ZeroDatumInput{
		Pipeline:        pl.Pipeline.Name,
		QualityDeclared: qualityDeclared,
		Report:          report,
		QualityErr:      qerr,
	}
	var bindings []inputBinding
	if inputs != nil && len(inputs.Bindings) > 0 {
		bindings = inputs.Bindings
	} else if rec != nil {
		bindings = rec.InputBindings
	}
	if rec != nil {
		in.JobID = rec.ID
		if in.Pipeline == "" {
			in.Pipeline = rec.Pipeline
		}
	}
	neutral := make([]quality.ZeroDatumBinding, 0, len(bindings))
	for _, b := range bindings {
		neutral = append(neutral, quality.ZeroDatumBinding{Label: bindingLabel(b), Commit: b.Commit})
	}
	in.UnresolvedSides = quality.UnresolvedPairingSides(neutral)
	return in
}
