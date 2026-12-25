package cli

// Unified revision comparison verbs: `sandman compare <base> <head>` (an
// explicit base/head review) and `sandman explain revision <repo@rev>` (one
// revision against its resolved parent). Both render the same deterministic
// client.RevisionComparison document returned by GET /api/v1/datasets/compare;
// --json emits that document unchanged and human output renders the eight
// answers in fixed order with statuses, reasons, evidence, gaps, and next
// drill-down commands.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/promotion"
)

// revisionCompareFlags are the shared flags for `compare` and
// `explain revision`.
type revisionCompareFlags struct {
	destination      string
	jobsLimit        int
	maxFiles         int
	maxRows          int
	maxBytes         int
	recordPath       string
	recordKey        string
	recordMaxRows    int
	recordMaxBytes   int
	recordMaxChanges int
	assumptions      costAssumptionFlags
	asJSON           bool
}

func (f *revisionCompareFlags) add(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.destination, "destination", "",
		"optional same-repo promotion destination (<repo>@<branch> or bare branch) to plan against")
	cmd.Flags().IntVar(&f.jobsLimit, "jobs-limit", 0,
		"producer-list and impact job bound (0 uses the server default; capped at 1000)")
	cmd.Flags().IntVar(&f.maxFiles, "max-files", 0,
		"per-side profiling file bound (0 uses the server default; capped at 200)")
	cmd.Flags().IntVar(&f.maxRows, "max-rows", 0,
		"per-side profiling row bound per table (0 uses the server default; capped at 5000)")
	cmd.Flags().IntVar(&f.maxBytes, "max-bytes", 0,
		"per-side profiling byte bound (0 uses the server default; capped at 8 MiB)")
	cmd.Flags().StringVar(&f.recordPath, "record-path", "",
		"explicit CSV path in both revisions for additive bounded keyed record comparison")
	cmd.Flags().StringVar(&f.recordKey, "record-key", "",
		"explicit CSV header column used as the record key (required with --record-path)")
	cmd.Flags().IntVar(&f.recordMaxRows, "record-max-rows", 0,
		"maximum CSV data rows read per side (0 uses the server default; capped at 5000)")
	cmd.Flags().IntVar(&f.recordMaxBytes, "record-max-bytes", 0,
		"maximum CSV bytes read per side (0 uses the server default; capped at 4 MiB)")
	cmd.Flags().IntVar(&f.recordMaxChanges, "record-max-changes", 0,
		"maximum added/removed/modified entries listed (0 uses the server default; capped at 200)")
	f.assumptions.add(cmd)
	cmd.Flags().BoolVar(&f.asJSON, "json", false, "emit the stable JSON revision comparison document")
	productFlagErrors(cmd, &f.asJSON)
}

// buildQuery validates local flags and revision arguments and constructs the
// GET /api/v1/datasets/compare query. An empty baseArg selects parent base
// resolution (`explain revision`); a non-empty baseArg must resolve to the
// same repository as head. Every error here is a usage error (exit 2).
func (f *revisionCompareFlags) buildQuery(cmd *cobra.Command, verb, baseArg, headArg string) (client.RevisionComparisonQuery, error) {
	var q client.RevisionComparisonQuery
	if f.jobsLimit < 0 {
		return q, fmt.Errorf("%s: --jobs-limit must not be negative", verb)
	}
	if f.maxFiles < 0 {
		return q, fmt.Errorf("%s: --max-files must not be negative", verb)
	}
	if f.maxRows < 0 {
		return q, fmt.Errorf("%s: --max-rows must not be negative", verb)
	}
	if f.maxBytes < 0 {
		return q, fmt.Errorf("%s: --max-bytes must not be negative", verb)
	}
	if f.recordPath == "" && f.recordKey == "" {
		if f.recordMaxRows != 0 || f.recordMaxBytes != 0 || f.recordMaxChanges != 0 {
			return q, fmt.Errorf("%s: --record-max-* flags require --record-path and --record-key", verb)
		}
	}
	if (f.recordPath == "") != (f.recordKey == "") {
		return q, fmt.Errorf("%s: --record-path and --record-key must be provided together", verb)
	}
	for _, c := range []struct {
		name  string
		value int
	}{
		{"--record-max-rows", f.recordMaxRows},
		{"--record-max-bytes", f.recordMaxBytes},
		{"--record-max-changes", f.recordMaxChanges},
	} {
		if c.value < 0 {
			return q, fmt.Errorf("%s: %s must not be negative", verb, c.name)
		}
	}
	if _, err := client.ResolveCostAssumptions(f.assumptions.input(cmd)); err != nil {
		return q, fmt.Errorf("%s: %w", verb, err)
	}
	headRepo, headRef, err := parseDatasetRevisionArg(headArg)
	if err != nil {
		return q, fmt.Errorf("%s: head revision: %w", verb, err)
	}
	q.Repo = headRepo
	q.Ref = headRef
	if strings.TrimSpace(baseArg) != "" {
		baseRepo, baseRef, err := parseDatasetRevisionArg(baseArg)
		if err != nil {
			return q, fmt.Errorf("%s: base revision: %w", verb, err)
		}
		if baseRepo != headRepo {
			return q, fmt.Errorf("%s: base revision %q is in repository %q but head is in %q; revisions must share a repository (use 'sandman diff' for cross-repository comparisons)",
				verb, baseArg, baseRepo, headRepo)
		}
		q.Base = baseRef
	}
	if cmd.Flags().Changed("destination") || strings.TrimSpace(f.destination) != "" {
		raw := strings.TrimSpace(f.destination)
		if raw == "" {
			return q, fmt.Errorf("%s: --destination must not be empty", verb)
		}
		dest, err := promotion.ParseDestinationRef(raw)
		if err != nil {
			return q, fmt.Errorf("%s: --destination: %w", verb, err)
		}
		if dest.Repo != "" && dest.Repo != headRepo {
			return q, fmt.Errorf("%s: destination %q is in repository %q but head is in %q; destination must be the same repository",
				verb, raw, dest.Repo, headRepo)
		}
		q.Destination = headRepo + "@" + dest.Branch
	}
	q.JobsLimit = f.jobsLimit
	q.MaxFiles = f.maxFiles
	q.MaxRows = f.maxRows
	q.MaxBytes = f.maxBytes
	q.RecordPath = f.recordPath
	q.RecordKey = f.recordKey
	q.RecordMaxRows = f.recordMaxRows
	q.RecordMaxBytes = f.recordMaxBytes
	q.RecordMaxChanges = f.recordMaxChanges
	q.Assumptions = f.assumptions.input(cmd)
	return q, nil
}

func newRevisionCompareCmd() *cobra.Command {
	var flags revisionCompareFlags
	cmd := &cobra.Command{
		Use:   "compare <base> <head>",
		Short: "compare two dataset revisions across changes, inputs, pipeline, schema, quality, cost, promotion, and downstream",
		Long: `Compare two dataset revisions in one deterministic, read-only review over
the resolved (base, head) pair. Each argument is repo@rev, where rev resolves
as a commit id, branch head, or tag (a plain repo means its master branch);
both revisions must share a repository.

The report answers eight questions in fixed order: changes, inputs,
pipeline identity, schema deltas, quality/contract deltas, cost differences,
promotion suitability, and downstream impact. Every answer carries an explicit
status, structured reasons, pinned evidence targets, gaps, and truncation and
completeness flags; missing evidence is never reported as unchanged, passed,
or zero cost.

--destination evaluates an optional same-repo promotion destination plan
separately from revision-level production eligibility. --jobs-limit,
--max-files, --max-rows, and --max-bytes bound server work (0 uses the server
default); cost-assumption flags apply one shared assumption set to both sides.
--record-path and --record-key add a bounded keyed CSV record comparison for
one explicit file and header column (both required together; incomplete
conditions are reported explicitly). --json emits the exact
client.RevisionComparison document. Use diff, lineage, impact, explain
commit, and promote plan as drill-down views.`,
		Args:          jsonArgs(&flags.asJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, flags.asJSON, func() error {
				q, err := flags.buildQuery(cmd, "compare", args[0], args[1])
				if err != nil {
					return failProduct(cmd, flags.asJSON, ErrorCodeUsage, 2, 0, err, false)
				}
				res, err := cliClient().RevisionCompare(q)
				if err != nil {
					return fmt.Errorf("compare: %w", err)
				}
				if flags.asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.RevisionComparisonSchemaVersion, res)
				}
				printRevisionComparison(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	flags.add(cmd)
	return cmd
}

func newExplainRevisionCmd() *cobra.Command {
	var flags revisionCompareFlags
	cmd := &cobra.Command{
		Use:   "revision <repo@rev>",
		Short: "explain one dataset revision against its parent across changes, inputs, pipeline, schema, quality, cost, promotion, and downstream",
		Long: `Explain one dataset revision against its resolved parent (or report an
explicit null base when the revision has no parent) using the unified
revision comparison document. The revision argument is repo@rev, where rev
resolves as a commit id, branch head, or tag (a plain repo means its master
branch).

The eight answers, statuses, reasons, evidence targets, gaps, bounds, cost
assumptions, and optional --destination promotion plan are identical to
'sandman compare'. Use 'sandman compare <base> <head>' to compare two
explicit revisions. --record-path and --record-key add a bounded keyed CSV
record comparison for one explicit file and header column (both required
together; incomplete conditions are reported explicitly). --json emits the
exact client.RevisionComparison document.`,
		Args:          jsonArgs(&flags.asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, flags.asJSON, func() error {
				q, err := flags.buildQuery(cmd, "explain revision", "", args[0])
				if err != nil {
					return failProduct(cmd, flags.asJSON, ErrorCodeUsage, 2, 0, err, false)
				}
				res, err := cliClient().RevisionCompare(q)
				if err != nil {
					return fmt.Errorf("explain revision: %w", err)
				}
				if flags.asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.RevisionComparisonSchemaVersion, res)
				}
				printRevisionComparison(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	flags.add(cmd)
	return cmd
}

func printRevisionComparison(w io.Writer, r client.RevisionComparison) {
	var b strings.Builder
	renderRevisionComparison(&b, r)
	_, _ = io.WriteString(w, redactText(b.String()))
}

func renderRevisionComparison(w io.Writer, r client.RevisionComparison) {
	fmt.Fprintln(w, "revision comparison")
	fmt.Fprintf(w, "  base: %s source=%s\n", revisionLabelOrNone(r.Base), r.BaseSource)
	fmt.Fprintf(w, "  head: %s\n", cliRevisionLabel(r.Head))
	fmt.Fprintf(w, "  complete: %t truncated: %t gaps: %d\n", r.Complete, r.Truncated, len(r.Gaps))
	if !r.Complete {
		fmt.Fprintf(w, "  incomplete: gaps=%d truncated=%t (missing evidence is reported explicitly; unknown or not_applicable answers are not passes)\n",
			len(r.Gaps), r.Truncated)
	}
	fmt.Fprintf(w, "  bounds: jobsLimit=%d maxFiles=%d maxRows=%d maxBytes=%d\n",
		r.Bounds.JobsLimit, r.Bounds.MaxFiles, r.Bounds.MaxRows, r.Bounds.MaxBytes)
	renderRevisionAssessmentSide(w, "base", r.Assessment.Base)
	renderRevisionAssessmentSide(w, "head", r.Assessment.Head)

	renderRevisionWhatChanged(w, r.Answers.WhatChanged)
	renderRevisionInputs(w, r.Answers.Inputs)
	renderRevisionPipeline(w, r.Answers.Pipeline)
	renderRevisionSchema(w, r.Answers.Schema)
	renderRevisionQuality(w, r.Answers.Quality)
	renderRevisionCost(w, r.Answers.Cost)
	renderRevisionPromotion(w, r.Answers.Promotion)
	renderRevisionDownstream(w, r.Answers.Downstream)

	renderRevisionTopGaps(w, r.Gaps)
	renderRevisionNextSteps(w, r)
}

func revisionLabelOrNone(r *client.DatasetRevisionRef) string {
	if r == nil {
		return "(none)"
	}
	return cliRevisionLabel(*r)
}

func renderRevisionAssessmentSide(w io.Writer, label string, s *client.AssessmentSummary) {
	if s == nil {
		fmt.Fprintf(w, "  assessment %s: (none)\n", label)
		return
	}
	fmt.Fprintf(w, "  assessment %s: %s\n", label, assessmentSummaryText(s))
	for _, reason := range s.Reasons {
		line := fmt.Sprintf("    - reason %s blocking=%t", reason.Code, reason.Blocking)
		if reason.Message != "" {
			line += ": " + reason.Message
		}
		explainPrintln(w, line)
	}
	for _, warning := range s.Warnings {
		line := fmt.Sprintf("    - warning %s", warning.Code)
		if warning.Message != "" {
			line += ": " + warning.Message
		}
		explainPrintln(w, line)
	}
}

func renderRevisionAnswer(w io.Writer, name string, a client.RevisionComparisonAnswer) {
	fmt.Fprintf(w, "%s: status=%s complete=%t truncated=%t reasons=%d evidence=%d gaps=%d\n",
		name, a.Status, a.Complete, a.Truncated, len(a.Reasons), len(a.Evidence), len(a.Gaps))
	for _, reason := range a.Reasons {
		line := fmt.Sprintf("  reason %s", reason.Code)
		if reason.Message != "" {
			line += ": " + reason.Message
		}
		explainPrintln(w, line)
	}
	for _, gap := range a.Gaps {
		fmt.Fprintf(w, "  gap %s %s: %s\n", gap.Code, gap.Subject, gap.Message)
	}
	for _, ev := range a.Evidence {
		fmt.Fprintf(w, "  evidence %s %s -> %s\n", ev.Kind, ev.ID, ev.Target)
	}
}

func renderRevisionWhatChanged(w io.Writer, r client.RevisionComparisonWhatChanged) {
	renderRevisionAnswer(w, "changes", r.RevisionComparisonAnswer)
	fmt.Fprintf(w, "  renameDetection: %s\n", r.RenameDetection)
	fmt.Fprintf(w, "  summary: added=%d modified=%d deleted=%d unchanged=%d totalChanges=%d addedBytes=%d modifiedOldBytes=%d modifiedNewBytes=%d deletedBytes=%d\n",
		r.Summary.Added, r.Summary.Modified, r.Summary.Deleted, r.Summary.Unchanged,
		r.Summary.TotalChanges, r.Summary.AddedBytes, r.Summary.ModifiedOldBytes,
		r.Summary.ModifiedNewBytes, r.Summary.DeletedBytes)
	if r.RecordDiff != nil {
		renderRecordDiff(w, *r.RecordDiff, "  ")
	}
}

func renderRevisionInputs(w io.Writer, r client.RevisionComparisonInputs) {
	renderRevisionAnswer(w, "inputs", r.RevisionComparisonAnswer)
	if r.Base == nil {
		explainPrintln(w, "  base: (none)")
	} else {
		fmt.Fprintf(w, "  base: producers=%d inputCommits=%s\n", len(r.Base.Producers), explainList(r.Base.InputCommits))
		for _, p := range r.Base.Producers {
			fmt.Fprintf(w, "    producer %s\n", revisionProducerText(p))
		}
	}
	fmt.Fprintf(w, "  head: producers=%d inputCommits=%s\n", len(r.Head.Producers), explainList(r.Head.InputCommits))
	for _, p := range r.Head.Producers {
		fmt.Fprintf(w, "    producer %s\n", revisionProducerText(p))
	}
	for _, ch := range r.Changes {
		line := fmt.Sprintf("  change pipeline=%s kind=%s key=%s repo=%s@%s connector=%s change=%s fields=%s",
			ch.Pipeline, ch.Kind, ch.Key, ch.Repo, ch.Branch, ch.Connector, ch.Change, explainList(ch.ChangedFields))
		if ch.Base != nil {
			line += " base=(" + revisionCommitmentText(*ch.Base) + ")"
		}
		if ch.Head != nil {
			line += " head=(" + revisionCommitmentText(*ch.Head) + ")"
		}
		explainPrintln(w, line)
	}
	for _, ch := range r.ChangedCommits {
		fmt.Fprintf(w, "  changedCommit %s %s\n", ch.Commit, ch.Change)
	}
	for _, c := range r.MissingCommits {
		fmt.Fprintf(w, "  missingCommit %s\n", c)
	}
}

func revisionProducerText(p client.RevisionComparisonProducer) string {
	parts := []string{"origin=" + p.Origin}
	if p.JobID != "" {
		parts = append(parts, "jobId="+p.JobID)
	}
	if p.Pipeline != "" {
		parts = append(parts, "pipeline="+p.Pipeline)
	}
	if p.PipelineVersion > 0 {
		parts = append(parts, fmt.Sprintf("pipelineVersion=%d", p.PipelineVersion))
	}
	if p.PipelineVersionRef != "" {
		parts = append(parts, "pipelineVersionRef="+p.PipelineVersionRef)
	}
	if p.SpecCommit != "" {
		parts = append(parts, "specCommit="+p.SpecCommit)
	}
	if p.OutputCommit != "" {
		parts = append(parts, "outputCommit="+p.OutputCommit)
	}
	if p.State != "" {
		parts = append(parts, "state="+p.State)
	}
	if p.ManifestID != "" {
		parts = append(parts, "manifestId="+p.ManifestID)
	}
	parts = append(parts, fmt.Sprintf("manifestAvailable=%t", p.ManifestAvailable))
	parts = append(parts, fmt.Sprintf("sourceCommitments=%d", len(p.SourceCommitments)))
	parts = append(parts, "inputCommits="+explainList(p.InputCommits))
	return strings.Join(parts, " ")
}

func revisionCommitmentText(c client.RevisionComparisonCommitment) string {
	parts := []string{"kind=" + c.Kind, fmt.Sprintf("path=%v", c.Path)}
	add := func(name, value string) {
		if value != "" {
			parts = append(parts, name+"="+value)
		}
	}
	add("key", c.Key)
	add("name", c.Name)
	if c.Repo != "" || c.Branch != "" {
		parts = append(parts, "repo="+c.Repo+"@"+c.Branch)
	}
	add("commit", c.Commit)
	add("connector", c.Connector)
	add("version", c.Version)
	add("specHash", c.SpecHash)
	add("sourceIdentityHash", c.SourceIdentityHash)
	add("runId", c.RunID)
	add("manifestDigest", c.ManifestDigest)
	add("beforeCheckpointDigest", c.BeforeCheckpointDigest)
	add("afterCheckpointDigest", c.AfterCheckpointDigest)
	return strings.Join(parts, " ")
}

func renderRevisionPipeline(w io.Writer, r client.RevisionComparisonPipeline) {
	renderRevisionAnswer(w, "pipeline", r.RevisionComparisonAnswer)
	if r.Base == nil {
		explainPrintln(w, "  base: (none)")
	} else {
		fmt.Fprintf(w, "  base: producers=%d\n", len(r.Base.Producers))
		for _, p := range r.Base.Producers {
			fmt.Fprintf(w, "    producer %s\n", revisionPipelineProducerText(p))
		}
	}
	fmt.Fprintf(w, "  head: producers=%d\n", len(r.Head.Producers))
	for _, p := range r.Head.Producers {
		fmt.Fprintf(w, "    producer %s\n", revisionPipelineProducerText(p))
	}
	for _, ch := range r.Changes {
		fmt.Fprintf(w, "  change pipeline=%s origin=%s change=%s fields=%s\n",
			ch.Pipeline, ch.Origin, ch.Change, explainList(ch.ChangedFields))
		for _, field := range ch.Fields {
			fmt.Fprintf(w, "    field %s base=%s head=%s changed=%t\n",
				field.Field, field.Base, field.Head, field.Changed)
		}
		if ch.Base != nil {
			fmt.Fprintf(w, "    base %s\n", revisionPipelineProducerText(*ch.Base))
		}
		if ch.Head != nil {
			fmt.Fprintf(w, "    head %s\n", revisionPipelineProducerText(*ch.Head))
		}
	}
}

func revisionPipelineProducerText(p client.RevisionComparisonPipelineProducer) string {
	parts := []string{"origin=" + p.Origin}
	add := func(name, value string) {
		if value != "" {
			parts = append(parts, name+"="+value)
		}
	}
	add("jobId", p.JobID)
	add("pipeline", p.Pipeline)
	if p.PipelineVersion > 0 {
		parts = append(parts, fmt.Sprintf("pipelineVersion=%d", p.PipelineVersion))
	}
	add("pipelineVersionRef", p.PipelineVersionRef)
	add("specCommit", p.SpecCommit)
	add("outputCommit", p.OutputCommit)
	parts = append(parts, fmt.Sprintf("pipelineVersionAvailable=%t", p.PipelineVersionAvailable))
	add("pipelineVersionDigest", p.PipelineVersionDigest)
	add("executionPlanHash", p.ExecutionPlanHash)
	parts = append(parts, fmt.Sprintf("executionPlanAvailable=%t", p.ExecutionPlanAvailable))
	add("executionPlanMode", p.ExecutionPlanMode)
	add("executionIdentityKey", p.ExecutionIdentityKey)
	add("image", p.Image)
	add("imageDigest", p.ImageDigest)
	add("manifestId", p.ManifestID)
	parts = append(parts, fmt.Sprintf("manifestAvailable=%t", p.ManifestAvailable))
	add("manifestDigest", p.ManifestDigest)
	add("transformHash", p.TransformHash)
	add("worker", p.Worker)
	add("workerKind", p.WorkerKind)
	parts = append(parts, "workerLabels="+explainList(p.WorkerLabels))
	return strings.Join(parts, " ")
}

func renderRevisionSchema(w io.Writer, r client.RevisionComparisonSchema) {
	renderRevisionAnswer(w, "schema", r.RevisionComparisonAnswer)
	fmt.Fprintf(w, "  scope: %s\n", r.Scope)
	renderRevisionSchemaSide(w, "base", r.Base)
	renderRevisionSchemaSide(w, "head", &r.Head)
	for _, ch := range r.Delta.SchemaChanges {
		line := fmt.Sprintf("  schemaChange path=%s kind=%s", ch.Path, ch.Kind)
		if ch.Column != "" {
			line += " column=" + ch.Column
		}
		if ch.From != "" {
			line += " from=" + ch.From
		}
		if ch.To != "" {
			line += " to=" + ch.To
		}
		explainPrintln(w, line)
	}
	for _, f := range r.Delta.Formats {
		fmt.Fprintf(w, "  formatDelta format=%s baseFiles=%d headFiles=%d baseBytes=%d headBytes=%d filesDelta=%d bytesDelta=%d\n",
			f.Format, f.BaseFiles, f.HeadFiles, f.BaseBytes, f.HeadBytes, f.FilesDelta, f.BytesDelta)
	}
	fmt.Fprintf(w, "  delta: totalFilesDelta=%d totalBytesDelta=%d tabularFilesDelta=%d filesProfiledDelta=%d\n",
		r.Delta.TotalFilesDelta, r.Delta.TotalBytesDelta, r.Delta.TabularFilesDelta, r.Delta.FilesProfiledDelta)
}

func renderRevisionSchemaSide(w io.Writer, label string, side *client.RevisionComparisonSchemaSide) {
	if side == nil {
		fmt.Fprintf(w, "  %s: (none)\n", label)
		return
	}
	fmt.Fprintf(w, "  %s: totalFiles=%d totalBytes=%d tabularFiles=%d filesProfiled=%d bytesRead=%d formats=%s limits=maxFiles=%d,maxRows=%d,maxBytes=%d\n",
		label, side.Summary.TotalFiles, side.Summary.TotalBytes, side.Summary.TabularFiles,
		side.Summary.FilesProfiled, side.Summary.BytesRead, revisionFormatList(side.Formats),
		side.Limits.MaxFiles, side.Limits.MaxRows, side.Limits.MaxBytes)
}

func revisionFormatList(formats []client.DatasetProfileFormat) string {
	if len(formats) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(formats))
	for _, f := range formats {
		parts = append(parts, fmt.Sprintf("%s(%d files,%d bytes)", f.Format, f.Files, f.Bytes))
	}
	return strings.Join(parts, ",")
}

func renderRevisionQuality(w io.Writer, r client.RevisionComparisonQuality) {
	renderRevisionAnswer(w, "quality", r.RevisionComparisonAnswer)
	fmt.Fprintf(w, "  base: %s\n", revisionQualitySideText(r.Base))
	fmt.Fprintf(w, "  head: %s\n", revisionQualitySideText(&r.Head))
	fmt.Fprintf(w, "  delta: outcomeChanged=%t baseOutcome=%s headOutcome=%s findingsDelta breaking=%d warning=%d info=%d\n",
		r.Delta.OutcomeChanged, r.Delta.BaseOutcome, r.Delta.HeadOutcome,
		r.Delta.FindingsDelta.Breaking, r.Delta.FindingsDelta.Warning, r.Delta.FindingsDelta.Info)
	for _, ch := range r.Delta.ProducerChanges {
		fmt.Fprintf(w, "  producerChange pipeline=%s change=%s fields=%s baseJobId=%s headJobId=%s baseState=%s headState=%s\n",
			ch.Pipeline, ch.Change, explainList(ch.ChangedFields), ch.BaseJobID, ch.HeadJobID, ch.BaseState, ch.HeadState)
	}
	for _, ch := range r.Delta.ContractChanges {
		line := fmt.Sprintf("  contractChange contract=%s@%d pathGlob=%s change=%s fields=%s baseOutcome=%s headOutcome=%s",
			ch.Contract.Name, ch.Contract.Version, ch.PathGlob, ch.Change, explainList(ch.ChangedFields), ch.BaseOutcome, ch.HeadOutcome)
		if ch.BaseFindings != nil {
			line += fmt.Sprintf(" baseFindings breaking=%d warning=%d info=%d", ch.BaseFindings.Breaking, ch.BaseFindings.Warning, ch.BaseFindings.Info)
		}
		if ch.HeadFindings != nil {
			line += fmt.Sprintf(" headFindings breaking=%d warning=%d info=%d", ch.HeadFindings.Breaking, ch.HeadFindings.Warning, ch.HeadFindings.Info)
		}
		explainPrintln(w, line)
	}
}

func revisionQualitySideText(q *client.DatasetQuality) string {
	if q == nil {
		return "(none)"
	}
	return fmt.Sprintf("outcome=%s producerJobs=%d contractBindings=%d contractEvaluations=%d jobsTruncated=%t complete=%t truncated=%t gaps=%d",
		q.Outcome, len(q.ProducerJobs), len(q.ContractBindings), len(q.ContractEvaluations),
		q.JobsTruncated, q.Complete, q.Truncated, len(q.Gaps))
}

func renderRevisionCost(w io.Writer, r client.RevisionComparisonCost) {
	renderRevisionAnswer(w, "cost", r.RevisionComparisonAnswer)
	fmt.Fprintf(w, "  assumptions: %s\n", costAssumptionsText(r.Assumptions))
	for _, note := range r.Notes {
		fmt.Fprintf(w, "  note: %s\n", note)
	}
	renderRevisionCostSide(w, "base", r.Base, r.Assumptions.Currency)
	renderRevisionCostSide(w, "head", &r.Head, r.Assumptions.Currency)
	fmt.Fprintf(w, "  delta: currency=%s total=(%s) cpuCompute=(%s) gpuCompute=(%s) electricity=(%s) storage=(%s)\n",
		r.Delta.Currency, costDeltaText(r.Delta.Total), costDeltaText(r.Delta.CPUCompute),
		costDeltaText(r.Delta.GPUCompute), costDeltaText(r.Delta.Electricity), costDeltaText(r.Delta.Storage))
	mu := r.Delta.MeasuredUsage
	line := fmt.Sprintf("  measuredUsageDelta: available=%t cpuSeconds=%.6f gpuSeconds=%.6f executionSeconds=%.6f wallSeconds=%.6f incrementalStorageBytes=%d",
		mu.Available, mu.CPUSeconds, mu.GPUSeconds, mu.ExecutionSeconds, mu.WallSeconds, mu.IncrementalStorageBytes)
	if mu.Reason != "" {
		line += " reason=" + mu.Reason
	}
	explainPrintln(w, line)
}

func renderRevisionCostSide(w io.Writer, label string, side *client.RevisionComparisonCostSide, currency string) {
	if side == nil {
		fmt.Fprintf(w, "  %s: (none)\n", label)
		return
	}
	fmt.Fprintf(w, "  %s: items=%d missingUsageJobs=%s unavailableProducers=%d truncated=%t complete=%t\n",
		label, len(side.Items), explainList(side.MissingUsageJobs), len(side.UnavailableProducers), side.Truncated, side.Complete)
	fmt.Fprintf(w, "    measured usage: %s\n", costMeasuredUsageText(side.MeasuredUsage))
	renderCostBreakdown(w, "    ", side.Estimate, currency)
	for _, it := range side.Items {
		line := fmt.Sprintf("    item %s:%s", it.Kind, it.ID)
		if it.JobID != "" {
			line += " jobId=" + it.JobID
		}
		if it.Pipeline != "" {
			line += " pipeline=" + it.Pipeline
		}
		if it.State != "" {
			line += " state=" + it.State
		}
		if it.Revision != "" {
			line += " revision=" + it.Revision
		}
		if it.Branch != "" {
			line += " branch=" + it.Branch
		}
		line += fmt.Sprintf(" usageKnown=%t", it.UsageKnown)
		if it.MissingReason != "" {
			line += " missingReason=" + it.MissingReason
		}
		line += " estimate=(" + costLineText(it.Estimate.Total) + ")"
		explainPrintln(w, line)
	}
	for _, unavailable := range side.UnavailableProducers {
		fmt.Fprintf(w, "    unavailableProducer %s:%s pipeline=%s reason=%s\n",
			unavailable.Kind, unavailable.ID, unavailable.Pipeline, unavailable.Reason)
	}
}

func renderRevisionPromotion(w io.Writer, r client.RevisionComparisonPromotion) {
	renderRevisionAnswer(w, "promotion", r.RevisionComparisonAnswer)
	fmt.Fprintf(w, "  headClassification: %s productionEligible=%t\n", r.HeadClassification, r.HeadProductionEligible)
	renderRevisionAssessmentSide(w, "base", r.Assessment.Base)
	renderRevisionAssessmentSide(w, "head", r.Assessment.Head)
	for _, ch := range r.AssessmentChanges {
		fmt.Fprintf(w, "  assessmentChange field=%s base=%s head=%s\n", ch.Field, ch.Base, ch.Head)
	}
	if r.Destination == nil {
		explainPrintln(w, "  destination: (none)")
		return
	}
	d := r.Destination
	rollback := "(none)"
	if d.RollbackRevision != nil {
		rollback = *d.RollbackRevision
	}
	fmt.Fprintf(w, "  destination: %s repo=%s branch=%s policySource=%s validationPolicy=%s allowEmpty=%t\n",
		d.Ref, d.Repo, d.Branch, d.DestinationPolicySource, d.ValidationPolicy, d.AllowEmpty)
	fmt.Fprintf(w, "    expectedDestinationHead=%s resultRevision=%s rollbackRevision=%s noChanges=%t planHash=%s applyable=%t\n",
		d.ExpectedDestinationHead, d.ResultRevision, rollback, d.NoChanges, d.PlanHash, d.Applyable)
	for _, b := range d.Blocking {
		line := fmt.Sprintf("    blocking %s", b.Code)
		if b.Message != "" {
			line += ": " + b.Message
		}
		if len(b.CheckIDs) > 0 {
			line += " checkIds=" + explainList(b.CheckIDs)
		}
		if len(b.Reasons) > 0 {
			line += " reasons=" + explainList(b.Reasons)
		}
		if b.ProducerJobID != "" {
			line += " producerJobId=" + b.ProducerJobID
		}
		explainPrintln(w, line)
	}
	for _, warning := range d.Warnings {
		explainPrintln(w, "    warning "+warning)
	}
	fmt.Fprintf(w, "    validation: policy=%s outcome=%s revision=%s checks=%d overridden=%t\n",
		d.Validation.Policy, d.Validation.Outcome, d.Validation.Revision,
		len(d.Validation.Checks), d.Validation.Overridden)
	for _, check := range d.Validation.Checks {
		line := fmt.Sprintf("      check %s kind=%s required=%t status=%s", check.ID, check.Kind, check.Required, check.Status)
		if check.Pipeline != "" {
			line += " pipeline=" + check.Pipeline
		}
		if check.Reason != "" {
			line += " reason=" + check.Reason
		}
		explainPrintln(w, line)
	}
	fmt.Fprintf(w, "    delivery: key=%s existing=%t existingState=%s notify=%t action=%s reason=%s\n",
		d.Delivery.Key, d.Delivery.Existing, d.Delivery.ExistingState,
		d.Delivery.Notify, d.Delivery.Action, d.Delivery.Reason)
	fmt.Fprintf(w, "    downstream: direct=%d downstream=%d willTrigger=%d estimatedJobs=%d\n",
		d.DownstreamSummary.Direct, d.DownstreamSummary.Downstream,
		d.DownstreamSummary.WillTrigger, d.DownstreamSummary.EstimatedJobs)
}

func renderRevisionDownstream(w io.Writer, r client.RevisionComparisonDownstream) {
	renderRevisionAnswer(w, "downstream", r.RevisionComparisonAnswer)
	renderRevisionDownstreamSide(w, "base", r.Base)
	renderRevisionDownstreamSide(w, "head", &r.Head)
	fmt.Fprintf(w, "  delta: pipelinesAdded=%s pipelinesRemoved=%s pipelinesRetained=%s branchesAdded=%s branchesRemoved=%s branchesRetained=%s affectedJobsDelta=%d sameEffectiveBranch=%t staticPipelineSetsEqual=%t\n",
		explainList(r.Delta.PipelinesAdded), explainList(r.Delta.PipelinesRemoved), explainList(r.Delta.PipelinesRetained),
		explainList(r.Delta.BranchesAdded), explainList(r.Delta.BranchesRemoved), explainList(r.Delta.BranchesRetained),
		r.Delta.AffectedJobsDelta, r.Delta.SameEffectiveBranch, r.Delta.StaticPipelineSetsEqual)
	if r.Delta.Note != "" {
		fmt.Fprintf(w, "  note: %s\n", r.Delta.Note)
	}
	if r.Destination == nil {
		explainPrintln(w, "  destination: (none)")
		return
	}
	dest := r.Destination
	fmt.Fprintf(w, "  destination: repo=%s branch=%s deliveryAction=%s deliveryReason=%s notify=%t\n",
		dest.Repo, dest.Branch, dest.DeliveryAction, dest.DeliveryReason, dest.Notify)
	fmt.Fprintf(w, "    summary: direct=%d downstream=%d willTrigger=%d estimatedJobs=%d\n",
		dest.Summary.Direct, dest.Summary.Downstream, dest.Summary.WillTrigger, dest.Summary.EstimatedJobs)
}

func renderRevisionDownstreamSide(w io.Writer, label string, side *client.RevisionComparisonDownstreamSide) {
	if side == nil {
		fmt.Fprintf(w, "  %s: (none)\n", label)
		return
	}
	fmt.Fprintf(w, "  %s: revision=%s effectiveBranch=%s summary(direct=%d downstream=%d total=%d stopped=%d blocked=%d affectedJobs=%d) affectedBranches=%s truncated=%t warnings=%d\n",
		label, cliRevisionLabel(side.Revision), side.EffectiveBranch,
		side.Summary.Direct, side.Summary.Downstream, side.Summary.Total, side.Summary.Stopped,
		side.Summary.Blocked, side.Summary.AffectedJobs, explainList(side.AffectedBranches),
		side.Truncated, len(side.Warnings))
	for _, p := range side.AffectedPipelines {
		fmt.Fprintf(w, "    pipeline %s role=%s hop=%d state=%s stopped=%t version=%d jobCount=%d jobsTruncated=%t branches=%s via=%s\n",
			p.Pipeline, p.Role, p.Hop, p.State, p.Stopped, p.Version, p.JobCount,
			p.JobsTruncated, explainList(p.Branches), explainList(p.Via))
	}
	for _, warning := range side.Warnings {
		explainPrintln(w, "    warning "+warning)
	}
}

func renderRevisionTopGaps(w io.Writer, gaps []client.DatasetGap) {
	fmt.Fprintf(w, "all gaps: %d\n", len(gaps))
	for _, gap := range gaps {
		fmt.Fprintf(w, "  - %s %s: %s\n", gap.Code, gap.Subject, gap.Message)
	}
}

func renderRevisionNextSteps(w io.Writer, r client.RevisionComparison) {
	explainPrintln(w, "next steps:")
	if r.Base != nil {
		fmt.Fprintf(w, "  sandman diff %s %s\n", r.Base.PinnedArg(), r.Head.PinnedArg())
	}
	fmt.Fprintf(w, "  sandman lineage %s\n", r.Head.PinnedArg())
	fmt.Fprintf(w, "  sandman impact %s\n", r.Head.PinnedArg())
	fmt.Fprintf(w, "  sandman explain commit %s\n", r.Head.Commit)
	if r.Answers.Promotion.Destination != nil {
		fmt.Fprintf(w, "  sandman promote plan %s --to %s\n",
			r.Head.PinnedArg(), r.Answers.Promotion.Destination.Ref)
	}
}
