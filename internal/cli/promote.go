package cli

// Dataset promotion verbs. `sandman promote plan <source> --to <destination>`
// is a deterministic, read-only preview: revision diff and size deltas,
// provenance, validation outcomes, downstream impact, delivery preview,
// expected destination head, and rollback revision. See docs/promotion.md
// and docs/adr/0004-dataset-promotion.md.

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/promotion"
)

const cliPromoteMaxDiffFiles = client.PromotionDefaultMaxDiffFiles

// newPromoteCmd is the promote command group. Parent wiring: add
// newPromoteCmd() to dataPlaneCommands in internal/cli/cli.go.
func newPromoteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "promote",
		Short:         "preview, apply, and roll back dataset branch promotions",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.AddCommand(newPromotePlanCmd())
	return cmd
}

func newPromotePlanCmd() *cobra.Command {
	var to, policy string
	var allowEmpty, asJSON bool
	var maxDiffFiles int
	cmd := &cobra.Command{
		Use:   "plan <source> --to <destination>",
		Short: "show a deterministic, read-only promotion plan and impact preview",
		Long: `Compute a read-only promotion plan: source/destination revisions, file-level
diff and size deltas, pipeline provenance, recorded validation outcomes,
affected downstream pipelines, expected destination head, rollback revision,
and the delivery preview. Planning never moves a branch, creates a delivery,
spawns a job, or writes a promotion audit record.

Source refs are <repo>@<branch>, <repo>@<16-hex-commit>, or a bare
<16-hex-commit>. Destination is <repo>@<branch> or a bare branch in the
source repository. Tags resolve after branches using <repo>@<tag> then
<tag>. Path suffixes (:path) are rejected. Validation policy defaults to
require; advisory records an explicit override warning for failed or
unavailable validation evidence.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(to) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote plan: --to <destination> is required"), false)
				}
				if _, err := promotion.ParseSourceRef(args[0]); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote plan: %w", err), false)
				}
				if _, err := promotion.ParseDestinationRef(to); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote plan: %w", err), false)
				}
				normalizedPolicy, err := promotion.NormalizeValidationPolicy(policy)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote plan: %w", err), false)
				}
				if maxDiffFiles < 1 || maxDiffFiles > promotion.MaxDiffFiles {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("promote plan: --max-diff-files must be between 1 and %d", promotion.MaxDiffFiles), false)
				}
				res, err := cliClient().PromotePlan(client.PromotionPlanRequest{
					Action:           promotion.ActionPromote,
					Source:           args[0],
					Destination:      to,
					ValidationPolicy: normalizedPolicy,
					AllowEmpty:       allowEmpty,
					MaxDiffFiles:     maxDiffFiles,
				})
				if err != nil {
					return failPromotionRequest(cmd, asJSON, "promote plan", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.PromotionSchemaVersion, res); err != nil {
						return err
					}
				} else {
					printPromotionPlan(cmd.OutOrStdout(), res)
				}
				if !res.Applyable {
					msg := "promotion plan is not applyable"
					if len(res.Blocking) > 0 {
						parts := make([]string, 0, len(res.Blocking))
						for _, b := range res.Blocking {
							p := b.Code + ": " + b.Message
							if len(b.CheckIDs) > 0 {
								p += " (" + strings.Join(b.CheckIDs, ", ") + ")"
							}
							parts = append(parts, p)
						}
						msg += ": " + strings.Join(parts, "; ")
					}
					return failPromotionEnvelope(cmd, asJSON, ErrorCodeValidation, 1, 0, msg, &promotionEnvelopeDetails{blocking: res.Blocking}, fmt.Errorf("%s", msg))
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "destination ref (repo@branch, or bare branch in the source repo)")
	cmd.Flags().StringVar(&policy, "validation-policy", promotion.PolicyRequire, "validation policy: require or advisory")
	cmd.Flags().BoolVar(&allowEmpty, "allow-empty", false, "explicitly allow an empty source revision")
	cmd.Flags().IntVar(&maxDiffFiles, "max-diff-files", cliPromoteMaxDiffFiles, "maximum changed files listed (counts and totals stay exact)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable promotion plan JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

// promotionEnvelopeDetails carries additive promotion fields for the shared
// JSON error envelope (schema version 1).
type promotionEnvelopeDetails struct {
	reason                  string
	promotionID             string
	idempotencyKey          string
	expectedDestinationHead string
	currentDestinationHead  string
	blocking                []client.PromotionBlocking
	details                 []client.PromotionGap
}

type promotionJSONErrorEnvelope struct {
	SchemaVersion int                            `json:"schemaVersion"`
	Error         promotionJSONErrorEnvelopeBody `json:"error"`
}

type promotionJSONErrorEnvelopeBody struct {
	Code                    string                     `json:"code"`
	Message                 string                     `json:"message"`
	ExitCode                int                        `json:"exitCode"`
	Status                  int                        `json:"status,omitempty"`
	Reason                  string                     `json:"reason,omitempty"`
	PromotionID             string                     `json:"promotionId,omitempty"`
	IdempotencyKey          string                     `json:"idempotencyKey,omitempty"`
	ExpectedDestinationHead string                     `json:"expectedDestinationHead,omitempty"`
	CurrentDestinationHead  string                     `json:"currentDestinationHead,omitempty"`
	Blocking                []client.PromotionBlocking `json:"blocking,omitempty"`
	Details                 []client.PromotionGap      `json:"details,omitempty"`
}

func writePromotionJSONError(cmd *cobra.Command, code, message string, exitCode, status int, d *promotionEnvelopeDetails) {
	body := promotionJSONErrorEnvelopeBody{
		Code:     code,
		Message:  redactText(message),
		ExitCode: exitCode,
		Status:   status,
	}
	if d != nil {
		body.Reason = redactText(d.reason)
		body.PromotionID = d.promotionID
		body.IdempotencyKey = d.idempotencyKey
		body.ExpectedDestinationHead = d.expectedDestinationHead
		body.CurrentDestinationHead = d.currentDestinationHead
		body.Blocking = d.blocking
		body.Details = d.details
	}
	env := promotionJSONErrorEnvelope{SchemaVersion: JSONErrorSchemaVersion, Error: body}
	_ = writeJSONValue(cmd.ErrOrStderr(), env)
}

func failPromotionEnvelope(cmd *cobra.Command, jsonMode bool, code string, exitCode, status int, message string, d *promotionEnvelopeDetails, err error) error {
	if err == nil {
		err = errors.New(message)
	}
	if jsonMode {
		writePromotionJSONError(cmd, code, message, exitCode, status, d)
	} else {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "sandman:", redactText(message))
	}
	return &productError{code: code, exitCode: exitCode, status: status, reported: true, err: err}
}

// failPromotionRequest maps a daemon/client error into the CLI contract:
// usage/connection failures, generic HTTP status classification, and the
// additive promotion reason/details fields for typed promotion refusals.
func failPromotionRequest(cmd *cobra.Command, jsonMode bool, verb string, err error) error {
	var pe *client.PromotionError
	if errors.As(err, &pe) {
		code, exitCode := ErrorCodeOperation, 1
		switch {
		case pe.Status == http.StatusUnauthorized || pe.Status == http.StatusForbidden:
			code = ErrorCodeUnauthorized
		case pe.Status == http.StatusNotFound:
			code = ErrorCodeNotFound
		case pe.Status >= 400 && pe.Status < 500:
			code = ErrorCodeAPI
		case pe.Status >= 500:
			code = ErrorCodeAPI
		}
		msg := fmt.Sprintf("%s: %s", verb, pe.Error())
		details := &promotionEnvelopeDetails{
			reason:                  pe.Code,
			promotionID:             pe.PromotionID,
			idempotencyKey:          pe.IdempotencyKey,
			expectedDestinationHead: pe.ExpectedDestinationHead,
			currentDestinationHead:  pe.CurrentDestinationHead,
			blocking:                pe.Blocking,
			details:                 pe.Details,
		}
		return failPromotionEnvelope(cmd, jsonMode, code, exitCode, pe.Status, msg, details, err)
	}
	if isConnErr(err.Error()) {
		msg := fmt.Sprintf("%s: %v (daemon not reachable at %s — is it running? start it with `sandman daemon`)", verb, err, addr)
		return failPromotionEnvelope(cmd, jsonMode, ErrorCodeUnreachable, 1, 0, msg, nil, err)
	}
	code, exitCode, status := classifyProductError(err)
	msg := fmt.Sprintf("%s: %v", verb, err)
	return failPromotionEnvelope(cmd, jsonMode, code, exitCode, status, msg, nil, err)
}

func printPromotionPlan(w io.Writer, p client.PromotionPlan) {
	fmt.Fprintf(w, "promotion plan: %s (dry-run, applyable=%t)\n", p.Action, p.Applyable)
	fmt.Fprintf(w, "source: %s repo=%s branch=%s commit=%s originBranch=%s finished=%t empty=%t\n",
		p.Source.Ref, p.Source.Repo, p.Source.Branch, p.Source.Commit, p.Source.OriginBranch, p.Source.Finished, p.Source.Empty)
	if p.Source.Parent != "" {
		fmt.Fprintf(w, "  parent: %s\n", p.Source.Parent)
	}
	if p.Source.Description != "" {
		fmt.Fprintf(w, "  description: %s\n", p.Source.Description)
	}
	if p.Source.CreatedAt != "" {
		fmt.Fprintf(w, "  createdAt: %s\n", p.Source.CreatedAt)
	}
	fmt.Fprintf(w, "destination: %s repo=%s branch=%s openCommits=%s\n",
		p.Destination.Ref, p.Destination.Repo, p.Destination.Branch, explainList(p.Destination.OpenCommits))
	fmt.Fprintf(w, "expected head: %s\n", headLabel(p.ExpectedDestinationHead))
	fmt.Fprintf(w, "result revision: %s\n", headLabel(p.ResultRevision))
	rollback := "(none)"
	if p.RollbackRevision != nil {
		rollback = *p.RollbackRevision
	}
	fmt.Fprintf(w, "rollback revision: %s\n", rollback)
	if p.RollbackOf != "" {
		fmt.Fprintf(w, "rollback of: %s\n", p.RollbackOf)
	}
	fmt.Fprintf(w, "no changes: %t\n", p.NoChanges)
	fmt.Fprintf(w, "validation policy: %s (allowEmpty=%t)\n", p.ValidationPolicy, p.AllowEmpty)
	fmt.Fprintf(w, "plan hash: %s\n", p.PlanHash)
	if len(p.Blocking) == 0 {
		_, _ = fmt.Fprintln(w, "blocking: none")
	} else {
		_, _ = fmt.Fprintln(w, "blocking:")
		for _, b := range p.Blocking {
			line := fmt.Sprintf("  - %s: %s", b.Code, b.Message)
			if len(b.CheckIDs) > 0 {
				line += " (" + strings.Join(b.CheckIDs, ", ") + ")"
			}
			_, _ = fmt.Fprintln(w, line)
		}
	}
	if len(p.Warnings) > 0 {
		_, _ = fmt.Fprintln(w, "warnings:")
		for _, warn := range p.Warnings {
			fmt.Fprintf(w, "  - %s\n", warn)
		}
	}

	fmt.Fprintf(w, "diff: base=%s head=%s totalChanges=%d added=%d modified=%d deleted=%d\n",
		p.Diff.BaseRevision, p.Diff.HeadRevision, p.Diff.TotalChanges,
		p.Diff.Counts.Added, p.Diff.Counts.Modified, p.Diff.Counts.Deleted)
	fmt.Fprintf(w, "size: base=%d head=%d delta=%+d bytes (truncated=%t)\n",
		p.Diff.BaseBytes, p.Diff.HeadBytes, p.Diff.DeltaBytes, p.Diff.Truncated)
	for _, f := range p.Diff.Files {
		switch f.Change {
		case "added":
			fmt.Fprintf(w, "  + %s size=%d delta=%+d hash=%s\n", f.Path, f.NewSize, f.DeltaBytes, f.NewHash)
		case "deleted":
			fmt.Fprintf(w, "  - %s size=%d delta=%+d hash=%s\n", f.Path, f.BaseSize, f.DeltaBytes, f.BaseHash)
		default:
			fmt.Fprintf(w, "  ~ %s baseSize=%d newSize=%d delta=%+d baseHash=%s newHash=%s\n",
				f.Path, f.BaseSize, f.NewSize, f.DeltaBytes, f.BaseHash, f.NewHash)
		}
	}

	fmt.Fprintf(w, "provenance: sourceCommit=%s complete=%t producers=%d gaps=%d\n",
		p.Provenance.SourceCommit, p.Provenance.Complete, len(p.Provenance.ProducerJobs), len(p.Provenance.Unavailable))
	if len(p.Provenance.RecordedProvenance) > 0 {
		fmt.Fprintf(w, "  recorded provenance: %s\n", strings.Join(p.Provenance.RecordedProvenance, ", "))
	}
	for _, j := range p.Provenance.ProducerJobs {
		digest := "(unknown)"
		if j.ImageDigest != nil {
			digest = *j.ImageDigest
		}
		fmt.Fprintf(w, "  producer job %s pipeline=%s version=%d state=%s output=%s manifest=%s available=%t planHash=%s image=%s digest=%s\n",
			j.JobID, j.Pipeline, j.PipelineVersion, j.State, j.OutputCommit, j.ManifestID, j.ManifestAvailable, j.ExecutionPlanHash, j.Image, digest)
		for _, b := range j.InputBindings {
			fmt.Fprintf(w, "    binding key=%s repo=%s@%s commit=%s path=%v\n", b.Key, b.Repo, b.Branch, b.Commit, b.Path)
		}
		if len(j.InputCommits) > 0 {
			fmt.Fprintf(w, "    input commits: %s\n", strings.Join(j.InputCommits, ", "))
		}
	}
	for _, g := range p.Provenance.Unavailable {
		fmt.Fprintf(w, "  gap %s id=%s pipeline=%s: %s\n", g.Item, g.ID, g.Pipeline, g.Reason)
	}

	fmt.Fprintf(w, "validation: policy=%s outcome=%s revision=%s overridden=%t checks=%d\n",
		p.Validation.Policy, p.Validation.Outcome, p.Validation.Revision, p.Validation.Overridden, len(p.Validation.Checks))
	for _, c := range p.Validation.Checks {
		required := "required"
		if !c.Required {
			required = "optional"
		}
		fmt.Fprintf(w, "  [%s] %s %s pipeline=%s (%s)", c.Status, c.Kind, c.ID, c.Pipeline, required)
		if c.Reason != "" {
			fmt.Fprintf(w, ": %s", c.Reason)
		}
		_, _ = fmt.Fprintln(w)
	}

	fmt.Fprintf(w, "downstream: direct=%d downstream=%d willTrigger=%d estimatedJobs=%d\n",
		p.DownstreamSummary.Direct, p.DownstreamSummary.Downstream, p.DownstreamSummary.WillTrigger, p.DownstreamSummary.EstimatedJobs)
	for _, e := range p.Downstream {
		fmt.Fprintf(w, "  %s hop=%d pipeline=%s repo=%s@%s state=%s stopped=%t willTrigger=%t estimatedJobs=%d",
			e.Role, e.Hop, e.Pipeline, e.Repo, e.Branch, e.State, e.Stopped, e.WillTrigger, e.EstimatedJobs)
		if len(e.InputKeys) > 0 {
			fmt.Fprintf(w, " inputKeys=%s", strings.Join(e.InputKeys, ","))
		}
		if e.Reason != "" {
			fmt.Fprintf(w, " reason=%s", e.Reason)
		}
		_, _ = fmt.Fprintln(w)
	}

	fmt.Fprintf(w, "delivery: key=%s existing=%t state=%s notify=%t action=%s",
		p.Delivery.Key, p.Delivery.Existing, p.Delivery.ExistingState, p.Delivery.Notify, p.Delivery.Action)
	if p.Delivery.Reason != "" {
		fmt.Fprintf(w, " reason=%s", p.Delivery.Reason)
	}
	_, _ = fmt.Fprintln(w)
}
