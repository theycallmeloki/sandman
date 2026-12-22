package cli

// Dataset promotion verbs. `sandman promote plan <source> --to <destination>`
// is a deterministic, read-only preview: revision diff and size deltas,
// provenance, validation outcomes, downstream impact, delivery preview,
// expected destination head, and rollback revision. See docs/guides/promotion.md
// and docs/adr/0004-dataset-promotion.md.

import (
	"crypto/rand"
	"encoding/hex"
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
	cmd.AddCommand(newPromotePlanCmd(), newPromoteApplyCmd(), newPromoteRollbackCmd(), newPromoteInspectCmd(), newPromoteListCmd(), newPromoteApprovalCmd())
	return cmd
}

func newPromotePlanCmd() *cobra.Command {
	var to, policy, overrideActor, overrideReason string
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
				override, oerr := promotionOverrideFlag(overrideActor, overrideReason)
				if oerr != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote plan: %w", oerr), false)
				}
				res, err := cliClient().PromotePlan(client.PromotionPlanRequest{
					Action:           promotion.ActionPromote,
					Source:           args[0],
					Destination:      to,
					ValidationPolicy: normalizedPolicy,
					AllowEmpty:       allowEmpty,
					MaxDiffFiles:     maxDiffFiles,
					Override:         override,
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
	cmd.Flags().StringVar(&overrideActor, "override-actor", "", "explicit audited actor for exceptional promotion override")
	cmd.Flags().StringVar(&overrideReason, "override-reason", "", "explicit audited reason for exceptional promotion override")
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
	return failPromotionRequestWithKey(cmd, jsonMode, verb, err, "")
}

func failPromotionRequestWithKey(cmd *cobra.Command, jsonMode bool, verb string, err error, key string) error {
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
		if pe.Status >= 500 && key != "" {
			msg += fmt.Sprintf(" (idempotency key %s; retry the same request with the same key to reconcile)", key)
		}
		effectiveKey := pe.IdempotencyKey
		if effectiveKey == "" {
			effectiveKey = key
		}
		details := &promotionEnvelopeDetails{
			reason:                  pe.Code,
			promotionID:             pe.PromotionID,
			idempotencyKey:          effectiveKey,
			expectedDestinationHead: pe.ExpectedDestinationHead,
			currentDestinationHead:  pe.CurrentDestinationHead,
			blocking:                pe.Blocking,
			details:                 pe.Details,
		}
		return failPromotionEnvelope(cmd, jsonMode, code, exitCode, pe.Status, msg, details, err)
	}
	if isConnErr(err.Error()) {
		msg := fmt.Sprintf("%s: %v (daemon not reachable at %s — is it running? start it with `sandman daemon`)", verb, err, addr)
		var details *promotionEnvelopeDetails
		if key != "" {
			msg += fmt.Sprintf(" (idempotency key %s; outcome is ambiguous — retry the same request with the same key to reconcile)", key)
			details = &promotionEnvelopeDetails{idempotencyKey: key}
		}
		return failPromotionEnvelope(cmd, jsonMode, ErrorCodeUnreachable, 1, 0, msg, details, err)
	}
	code, exitCode, status := classifyProductError(err)
	msg := fmt.Sprintf("%s: %v", verb, err)
	var details *promotionEnvelopeDetails
	if key != "" {
		details = &promotionEnvelopeDetails{idempotencyKey: key}
	}
	return failPromotionEnvelope(cmd, jsonMode, code, exitCode, status, msg, details, err)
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
	if p.DownstreamPolicy != "" {
		fmt.Fprintf(w, "downstream policy: %s\n", p.DownstreamPolicy)
	}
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
		fmt.Fprintf(w, "  producer job %s pipeline=%s version=%d state=%s output=%s manifest=%s available=%t planHash=%s image=%s digest=%s",
			j.JobID, j.Pipeline, j.PipelineVersion, j.State, j.OutputCommit, j.ManifestID, j.ManifestAvailable, j.ExecutionPlanHash, j.Image, digest)
		if j.AssessmentOrigin != "" {
			fmt.Fprintf(w, " assessmentOrigin=%s", j.AssessmentOrigin)
		}
		if j.AssessmentID != "" {
			fmt.Fprintf(w, " assessmentId=%s", j.AssessmentID)
		}
		if j.AssessmentHash != "" {
			fmt.Fprintf(w, " assessmentHash=%s", j.AssessmentHash)
		}
		if j.Classification != "" {
			fmt.Fprintf(w, " classification=%s", j.Classification)
		}
		fmt.Fprintf(w, " productionEligible=%t", j.ProductionEligible)
		if j.DispositionID != "" {
			fmt.Fprintf(w, " dispositionId=%s", j.DispositionID)
		}
		if j.DispositionHash != "" {
			fmt.Fprintf(w, " dispositionHash=%s", j.DispositionHash)
		}
		if j.DispositionSource != "" {
			fmt.Fprintf(w, " dispositionSource=%s", j.DispositionSource)
		}
		if j.DispositionCompleteness != "" {
			fmt.Fprintf(w, " dispositionCompleteness=%s", j.DispositionCompleteness)
		}
		if j.DispositionOwnership != "" {
			fmt.Fprintf(w, " dispositionOwnership=%s", j.DispositionOwnership)
		}
		fmt.Fprintf(w, " producerRecordAvailable=%t\n", j.ProducerRecordAvailable)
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

	if mc := p.ManagedCommits; mc != nil {
		fmt.Fprintf(w, "managed commits: total=%d open=%d abandoned=%d retained=%d discarded=%d (non-destructive)\n",
			mc.Total, mc.Open, mc.Abandoned, mc.Retained, mc.Discarded)
	}
	fmt.Fprintf(w, "downstream: direct=%d downstream=%d willTrigger=%d estimatedJobs=%d",
		p.DownstreamSummary.Direct, p.DownstreamSummary.Downstream, p.DownstreamSummary.WillTrigger, p.DownstreamSummary.EstimatedJobs)
	if p.DownstreamSummary.Inconsistent > 0 {
		fmt.Fprintf(w, " inconsistent=%d", p.DownstreamSummary.Inconsistent)
	}
	if p.DownstreamSummary.Recompute > 0 {
		fmt.Fprintf(w, " recompute=%d", p.DownstreamSummary.Recompute)
	}
	if p.DownstreamSummary.Restore > 0 {
		fmt.Fprintf(w, " restore=%d", p.DownstreamSummary.Restore)
	}
	_, _ = fmt.Fprintln(w)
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
		if e.DownstreamOutcome != "" {
			fmt.Fprintf(w, "    outcome=%s", e.DownstreamOutcome)
			if e.RestoreTargetRevision != "" {
				fmt.Fprintf(w, " restoreTarget=%s", e.RestoreTargetRevision)
			}
			if e.RecomputeJobID != "" {
				fmt.Fprintf(w, " recomputeJob=%s", e.RecomputeJobID)
			}
			_, _ = fmt.Fprintln(w)
		}
		if e.Inconsistent {
			fmt.Fprintf(w, "    inconsistent: currentOutput=%s %s\n", e.CurrentOutputRevision, e.InconsistentReason)
		}
	}

	if p.Approval != nil {
		fmt.Fprintf(w, "approval: requiresApproval=%t policySource=%s policyHash=%s evidenceDigest=%s\n",
			p.Approval.RequiresApproval, p.Approval.PolicySource, p.Approval.PolicyHash, p.Approval.EvidenceDigest)
		for _, stage := range p.Approval.RequiredStages {
			fmt.Fprintf(w, "  required stage %s requiredApprovals=%d expiresAfter=%s\n", stage.ID, stage.RequiredApprovals, stage.ExpiresAfter)
		}
		for _, f := range p.Approval.Findings {
			fmt.Fprintf(w, "  risk gate %s action=%s outcome=%s", f.GateID, f.Action, f.Outcome)
			if f.Stage != "" {
				fmt.Fprintf(w, " stage=%s", f.Stage)
			}
			if f.Message != "" {
				fmt.Fprintf(w, " reason=%s", f.Message)
			}
			_, _ = fmt.Fprintln(w)
		}
	}
	fmt.Fprintf(w, "delivery: key=%s existing=%t state=%s notify=%t action=%s",
		p.Delivery.Key, p.Delivery.Existing, p.Delivery.ExistingState, p.Delivery.Notify, p.Delivery.Action)
	if p.Delivery.Reason != "" {
		fmt.Fprintf(w, " reason=%s", p.Delivery.Reason)
	}
	_, _ = fmt.Fprintln(w)
}

// newPromoteApplyCmd is `sandman promote apply`: the guarded, idempotent
// destination branch CAS with a durable audit manifest. Retrying with the
// same --idempotency-key (or the generated key reported in results/failures)
// reconciles a lost response without a second branch move or delivery.
func newPromoteApplyCmd() *cobra.Command {
	var to, expectHead, expectSource, expectPlan, policy, idemKey, overrideActor, overrideReason, approvalID, expectApproval string
	var allowEmpty, asJSON bool
	cmd := &cobra.Command{
		Use:   "apply <source> --to <destination> --expect-head <commit>",
		Short: "atomically promote a revision onto a destination branch with an audit manifest",
		Long: `Apply a guarded, idempotent promotion: the destination branch moves from
the exact expected head to the existing finished source revision in the same
repository (atomic compare-and-swap), records an immutable audit manifest,
and journals downstream delivery exactly once through the existing durable
delivery path. Stale heads, changed source/plan pins, failed required
validation, and missing evidence are refused before mutation. A no-op
(source already the destination head) writes no ref and triggers nothing.

A random 32-hex idempotency key is generated when --idempotency-key is
omitted and is reported in the result and failure envelopes; retry an
ambiguous/lost response with the same key to reconcile. --expect-head is
required and must match the reviewed plan's expectedDestinationHead.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(to) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: --to <destination> is required"), false)
				}
				if _, err := promotion.ParseSourceRef(args[0]); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: %w", err), false)
				}
				if _, err := promotion.ParseDestinationRef(to); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: %w", err), false)
				}
				if strings.TrimSpace(expectHead) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: --expect-head <commit> is required"), false)
				}
				if !validPromotionCommitPin(expectHead) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: --expect-head must be a 16-hex commit id"), false)
				}
				if expectSource != "" && !validPromotionCommitPin(expectSource) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: --expect-source must be a 16-hex commit id"), false)
				}
				if expectPlan != "" && !validPromotionPlanHashPin(expectPlan) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: --expect-plan must be a 64-hex lowercase SHA-256 plan hash"), false)
				}
				if approvalID != "" && !validPromotionApprovalID(approvalID) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: --approval must be an approval- approval record id"), false)
				}
				if expectApproval != "" {
					if !validPromotionApprovalHashPin(expectApproval) {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: --expect-approval must be a 64-hex lowercase SHA-256 approval hash"), false)
					}
					if approvalID == "" {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: --expect-approval requires --approval"), false)
					}
				}
				normalizedPolicy, err := promotion.NormalizeValidationPolicy(policy)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: %w", err), false)
				}
				override, oerr := promotionOverrideFlag(overrideActor, overrideReason)
				if oerr != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: %w", oerr), false)
				}
				key := idemKey
				if key == "" {
					key, err = generatePromotionIdempotencyKey()
					if err != nil {
						return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0, fmt.Errorf("promote apply: generate idempotency key: %w", err), false)
					}
				} else if err := promotion.ValidateIdempotencyKey(key); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote apply: %w", err), false)
				}
				res, err := cliClient().ApplyPromotion(client.PromotionApplyRequest{
					Action:                  promotion.ActionPromote,
					Source:                  args[0],
					Destination:             to,
					ExpectedDestinationHead: strings.ToLower(expectHead),
					ExpectedSourceCommit:    strings.ToLower(expectSource),
					ExpectedPlanHash:        expectPlan,
					ValidationPolicy:        normalizedPolicy,
					AllowEmpty:              allowEmpty,
					IdempotencyKey:          key,
					Override:                override,
					ApprovalID:              approvalID,
					ExpectedApprovalHash:    expectApproval,
				})
				if err != nil {
					return failPromotionRequestWithKey(cmd, asJSON, "promote apply", err, key)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.PromotionSchemaVersion, res); err != nil {
						return err
					}
					return nil
				}
				printPromotionRecord(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "destination ref (repo@branch, or bare branch in the source repo)")
	cmd.Flags().StringVar(&expectHead, "expect-head", "", "required exact destination head commit (CAS precondition)")
	cmd.Flags().StringVar(&expectSource, "expect-source", "", "optional exact resolved source commit pin")
	cmd.Flags().StringVar(&expectPlan, "expect-plan", "", "optional exact reviewed plan hash pin")
	cmd.Flags().StringVar(&policy, "validation-policy", promotion.PolicyRequire, "validation policy: require or advisory")
	cmd.Flags().BoolVar(&allowEmpty, "allow-empty", false, "explicitly allow an empty source revision")
	cmd.Flags().StringVar(&idemKey, "idempotency-key", "", "persistent apply key; generated 32-hex when omitted")
	cmd.Flags().StringVar(&overrideActor, "override-actor", "", "explicit audited actor for exceptional promotion override")
	cmd.Flags().StringVar(&overrideReason, "override-reason", "", "explicit audited reason for exceptional promotion override")
	cmd.Flags().StringVar(&approvalID, "approval", "", "approved approval record id authorizing this promotion when policy requires it")
	cmd.Flags().StringVar(&expectApproval, "expect-approval", "", "optional expected approval hash pin")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable promotion audit record JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

// newPromoteRollbackCmd is `sandman promote rollback`: preview or atomically
// restore the destination branch to the active promotion's recorded prior
// revision. Rollback never notifies downstream pipelines and is never chained
// recursively (a second rollback is refused until a new promotion applies).
func newPromoteRollbackCmd() *cobra.Command {
	var promotionID, expectHead, expectPlan, policy, downstream, idemKey, approvalID, expectApproval string
	var dryRun, allowEmpty, asJSON bool
	cmd := &cobra.Command{
		Use:   "rollback <destination>",
		Short: "restore a destination branch to its recorded prior revision without downstream replay",
		Long: `Restore the destination branch (canonical <repo>@<branch>) to the prior
revision recorded by the active completed promotion using the same guarded
compare-and-swap, validation policy, idempotent audit record, and lost-response
reconciliation as promote apply. --promotion selects an explicit promotion id,
which must be the latest completed operation for the destination; omit it to
select the active promotion. A second rollback is refused until a new promotion
is applied.

Rollback never creates, promotes, or consumes a downstream delivery and never
replays history. --dry-run computes the deterministic, read-only rollback plan.
Apply requires --expect-head matching the plan's expectedDestinationHead; a
random 32-hex idempotency key is generated when omitted and reported in results
and failure envelopes.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				destRef, err := promotion.ParseDestinationRef(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: %w", err), false)
				}
				if destRef.Bare || destRef.Repo == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: destination must be repo@branch"), false)
				}
				if promotionID != "" && !validPromotionRecordID(promotionID) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: --promotion must be a promo- promotion record id"), false)
				}
				if expectHead != "" && !validPromotionCommitPin(expectHead) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: --expect-head must be a 16-hex commit id"), false)
				}
				if expectPlan != "" && !validPromotionPlanHashPin(expectPlan) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: --expect-plan must be a 64-hex lowercase SHA-256 plan hash"), false)
				}
				normalizedPolicy, err := promotion.NormalizeValidationPolicy(policy)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: %w", err), false)
				}
				normalizedDownstream, err := promotion.NormalizeDownstreamPolicy(downstream)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: %w", err), false)
				}
				if dryRun {
					res, err := cliClient().PromotePlan(client.PromotionPlanRequest{
						Action:           promotion.ActionRollback,
						Destination:      args[0],
						PromotionID:      promotionID,
						ValidationPolicy: normalizedPolicy,
						DownstreamPolicy: normalizedDownstream,
						AllowEmpty:       allowEmpty,
					})
					if err != nil {
						return failPromotionRequest(cmd, asJSON, "promote rollback", err)
					}
					if asJSON {
						if err := writeVersionedJSON(cmd.OutOrStdout(), client.PromotionSchemaVersion, res); err != nil {
							return err
						}
					} else {
						printPromotionPlan(cmd.OutOrStdout(), res)
					}
					if !res.Applyable {
						msg := "rollback plan is not applyable"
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
				}
				if strings.TrimSpace(expectHead) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: --expect-head <commit> is required"), false)
				}
				if approvalID != "" && !validPromotionApprovalID(approvalID) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: --approval must be an approval- approval record id"), false)
				}
				if expectApproval != "" {
					if !validPromotionApprovalHashPin(expectApproval) {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: --expect-approval must be a 64-hex lowercase SHA-256 approval hash"), false)
					}
					if approvalID == "" {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: --expect-approval requires --approval"), false)
					}
				}
				key := idemKey
				if key == "" {
					key, err = generatePromotionIdempotencyKey()
					if err != nil {
						return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0, fmt.Errorf("promote rollback: generate idempotency key: %w", err), false)
					}
				} else if err := promotion.ValidateIdempotencyKey(key); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote rollback: %w", err), false)
				}
				res, err := cliClient().ApplyPromotion(client.PromotionApplyRequest{
					Action:                  promotion.ActionRollback,
					Destination:             args[0],
					PromotionID:             promotionID,
					ExpectedDestinationHead: strings.ToLower(expectHead),
					ExpectedPlanHash:        expectPlan,
					ValidationPolicy:        normalizedPolicy,
					DownstreamPolicy:        normalizedDownstream,
					AllowEmpty:              allowEmpty,
					IdempotencyKey:          key,
					ApprovalID:              approvalID,
					ExpectedApprovalHash:    expectApproval,
				})
				if err != nil {
					return failPromotionRequestWithKey(cmd, asJSON, "promote rollback", err, key)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.PromotionSchemaVersion, res); err != nil {
						return err
					}
					return nil
				}
				printPromotionRecord(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&promotionID, "promotion", "", "explicit promotion record id to roll back (default: latest active)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview the deterministic read-only rollback plan without mutation")
	cmd.Flags().StringVar(&expectHead, "expect-head", "", "required exact destination head commit (CAS precondition on apply)")
	cmd.Flags().StringVar(&expectPlan, "expect-plan", "", "optional exact reviewed rollback plan hash pin")
	cmd.Flags().StringVar(&policy, "validation-policy", promotion.PolicyRequire, "validation policy: require or advisory")
	cmd.Flags().StringVar(&downstream, "downstream", promotion.DownstreamNone, "rollback downstream policy: none, recompute, or restore")
	cmd.Flags().BoolVar(&allowEmpty, "allow-empty", false, "explicitly allow an empty rollback revision")
	cmd.Flags().StringVar(&idemKey, "idempotency-key", "", "persistent rollback key; generated 32-hex when omitted")
	cmd.Flags().StringVar(&approvalID, "approval", "", "approved approval record id authorizing this rollback when policy requires it")
	cmd.Flags().StringVar(&expectApproval, "expect-approval", "", "optional expected approval hash pin")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable promotion audit/plan JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

// promotionOverrideFlag parses the explicit audited exceptional override
// flags. Both actor and reason are required when either is supplied.
func promotionOverrideFlag(actor, reason string) (*client.PromotionOverrideRequest, error) {
	actor = strings.TrimSpace(actor)
	reason = strings.TrimSpace(reason)
	if actor == "" && reason == "" {
		return nil, nil
	}
	if actor == "" || reason == "" {
		return nil, fmt.Errorf("both --override-actor and --override-reason are required")
	}
	return &client.PromotionOverrideRequest{Actor: actor, Reason: reason}, nil
}

func validPromotionRecordID(id string) bool {
	if len(id) != len("promo-")+32 || !strings.HasPrefix(id, "promo-") || id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id[len("promo-"):])
	return err == nil
}

func newPromoteInspectCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "inspect <promotion-id>",
		Short:         "inspect a persisted promotion audit manifest",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				rec, err := cliClient().InspectPromotion(args[0])
				if err != nil {
					return failPromotionRequest(cmd, asJSON, "promote inspect", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.PromotionSchemaVersion, rec)
				}
				printPromotionRecord(cmd.OutOrStdout(), rec)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable promotion audit record JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newPromoteListCmd() *cobra.Command {
	var destination, status string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list persisted promotion audit manifests (newest first)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if limit < 1 || limit > 200 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote list: --limit must be between 1 and 200"), false)
				}
				res, err := cliClient().ListPromotions(destination, status, limit)
				if err != nil {
					return failPromotionRequest(cmd, asJSON, "promote list", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.PromotionSchemaVersion, res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "promotion records: %d (truncated=%t)\n", len(res.Promotions), res.Truncated)
				for _, rec := range res.Promotions {
					fmt.Fprintf(cmd.OutOrStdout(), "  %s action=%s status=%s destination=%s result=%s created=%s completed=%s\n",
						rec.ID, rec.Action, rec.Status, rec.Destination.Ref, rec.ResultRevision, rec.CreatedAt, rec.CompletedAt)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&destination, "destination", "", "filter by destination repo@branch")
	cmd.Flags().StringVar(&status, "status", "", "filter by record status")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum records returned (1..200)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable promotion list JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func validPromotionCommitPin(s string) bool {
	if len(s) != 16 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func validPromotionPlanHashPin(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func generatePromotionIdempotencyKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func printPromotionRecord(w io.Writer, rec client.PromotionRecord) {
	fmt.Fprintf(w, "promotion record: action=%s status=%s id=%s\n", rec.Action, rec.Status, rec.ID)
	fmt.Fprintf(w, "idempotency key: %s replayed=%t\n", rec.IdempotencyKey, rec.Replayed)
	fmt.Fprintf(w, "source: %s repo=%s branch=%s commit=%s originBranch=%s finished=%t empty=%t\n",
		rec.Source.Ref, rec.Source.Repo, rec.Source.Branch, rec.Source.Commit, rec.Source.OriginBranch, rec.Source.Finished, rec.Source.Empty)
	fmt.Fprintf(w, "destination: %s repo=%s branch=%s priorHead=%s resultingHead=%s\n",
		rec.Destination.Ref, rec.Destination.Repo, rec.Destination.Branch, headLabel(rec.Destination.PriorHead), headLabel(rec.Destination.ResultingHead))
	fmt.Fprintf(w, "expected head: %s\n", headLabel(rec.ExpectedDestinationHead))
	fmt.Fprintf(w, "result revision: %s\n", headLabel(rec.ResultRevision))
	rollback := "(none)"
	if rec.RollbackRevision != nil {
		rollback = *rec.RollbackRevision
	}
	fmt.Fprintf(w, "rollback revision: %s\n", rollback)
	if rec.RollbackOf != "" {
		fmt.Fprintf(w, "rollback of: %s\n", rec.RollbackOf)
	}
	fmt.Fprintf(w, "no changes: %t plan hash: %s\n", rec.NoChanges, rec.PlanHash)
	if rec.DownstreamPolicy != "" {
		fmt.Fprintf(w, "downstream policy: %s\n", rec.DownstreamPolicy)
	}
	fmt.Fprintf(w, "result: applied=%t branchMoved=%t fromHead=%s toHead=%s downstreamTriggered=%t",
		rec.Result.Applied, rec.Result.BranchMoved, headLabel(rec.Result.FromHead), headLabel(rec.Result.ToHead), rec.Result.DownstreamTriggered)
	if rec.Result.DownstreamRecomputed > 0 {
		fmt.Fprintf(w, " downstreamRecomputed=%d", rec.Result.DownstreamRecomputed)
	}
	if rec.Result.DownstreamRestored > 0 {
		fmt.Fprintf(w, " downstreamRestored=%d", rec.Result.DownstreamRestored)
	}
	if rec.Result.DeliveryKey != "" {
		fmt.Fprintf(w, " deliveryKey=%s", rec.Result.DeliveryKey)
	}
	if rec.Result.DeliveryAction != "" {
		fmt.Fprintf(w, " deliveryAction=%s", rec.Result.DeliveryAction)
	}
	if rec.Result.DeliveryStateAtCompletion != "" {
		fmt.Fprintf(w, " deliveryState=%s", rec.Result.DeliveryStateAtCompletion)
	}
	_, _ = fmt.Fprintln(w)
	if rec.Error != nil {
		fmt.Fprintf(w, "error: %s: %s\n", rec.Error.Code, rec.Error.Message)
		for _, b := range rec.Error.Blocking {
			line := fmt.Sprintf("  - %s: %s", b.Code, b.Message)
			if len(b.CheckIDs) > 0 {
				line += " (" + strings.Join(b.CheckIDs, ", ") + ")"
			}
			_, _ = fmt.Fprintln(w, line)
		}
	}
	fmt.Fprintf(w, "audit: created=%s applied=%s completed=%s\n", rec.CreatedAt, rec.AppliedAt, rec.CompletedAt)
	fmt.Fprintf(w, "diff: base=%s head=%s totalChanges=%d added=%d modified=%d deleted=%d\n",
		rec.Diff.BaseRevision, rec.Diff.HeadRevision, rec.Diff.TotalChanges,
		rec.Diff.Counts.Added, rec.Diff.Counts.Modified, rec.Diff.Counts.Deleted)
	fmt.Fprintf(w, "size: base=%d head=%d delta=%+d bytes (truncated=%t)\n",
		rec.Diff.BaseBytes, rec.Diff.HeadBytes, rec.Diff.DeltaBytes, rec.Diff.Truncated)
	for _, f := range rec.Diff.Files {
		fmt.Fprintf(w, "  %s %s baseSize=%d newSize=%d delta=%+d\n", f.Change, f.Path, f.BaseSize, f.NewSize, f.DeltaBytes)
	}
	fmt.Fprintf(w, "provenance: sourceCommit=%s complete=%t producers=%d gaps=%d\n",
		rec.Provenance.SourceCommit, rec.Provenance.Complete, len(rec.Provenance.ProducerJobs), len(rec.Provenance.Unavailable))
	for _, g := range rec.Provenance.Unavailable {
		fmt.Fprintf(w, "  gap %s id=%s pipeline=%s: %s\n", g.Item, g.ID, g.Pipeline, g.Reason)
	}
	fmt.Fprintf(w, "validation: policy=%s outcome=%s revision=%s overridden=%t checks=%d\n",
		rec.Validation.Policy, rec.Validation.Outcome, rec.Validation.Revision, rec.Validation.Overridden, len(rec.Validation.Checks))
	for _, c := range rec.Validation.Checks {
		fmt.Fprintf(w, "  [%s] %s %s pipeline=%s required=%t", c.Status, c.Kind, c.ID, c.Pipeline, c.Required)
		if c.Reason != "" {
			fmt.Fprintf(w, ": %s", c.Reason)
		}
		_, _ = fmt.Fprintln(w)
	}
	for _, e := range rec.Downstream {
		fmt.Fprintf(w, "downstream %s hop=%d pipeline=%s repo=%s@%s willTrigger=%t estimatedJobs=%d",
			e.Role, e.Hop, e.Pipeline, e.Repo, e.Branch, e.WillTrigger, e.EstimatedJobs)
		if e.Reason != "" {
			fmt.Fprintf(w, " reason=%s", e.Reason)
		}
		_, _ = fmt.Fprintln(w)
		if e.DownstreamOutcome != "" {
			fmt.Fprintf(w, "    outcome=%s", e.DownstreamOutcome)
			if e.RestoreTargetRevision != "" {
				fmt.Fprintf(w, " restoreTarget=%s", e.RestoreTargetRevision)
			}
			if e.RecomputeJobID != "" {
				fmt.Fprintf(w, " recomputeJob=%s", e.RecomputeJobID)
			}
			_, _ = fmt.Fprintln(w)
		}
		if e.Inconsistent {
			fmt.Fprintf(w, "    inconsistent: currentOutput=%s %s\n", e.CurrentOutputRevision, e.InconsistentReason)
		}
	}
	if rec.Approval != nil {
		fmt.Fprintf(w, "approval: id=%s status=%s hash=%s policyHash=%s evidenceDigest=%s\n",
			rec.Approval.ID, rec.Approval.Status, rec.Approval.ApprovalHash, rec.Approval.PolicyHash, rec.Approval.EvidenceDigest)
		if rec.Approval.ConsumedByPromotion != "" {
			fmt.Fprintf(w, "  consumedBy=%s at=%s\n", rec.Approval.ConsumedByPromotion, rec.Approval.ConsumedAt)
		}
		for _, stage := range rec.Approval.Stages {
			fmt.Fprintf(w, "  stage %s status=%s decisions=%d\n", stage.ID, stage.Status, len(stage.Decisions))
		}
	}
	fmt.Fprintf(w, "delivery: key=%s existing=%t state=%s notify=%t action=%s",
		rec.Delivery.Key, rec.Delivery.Existing, rec.Delivery.ExistingState, rec.Delivery.Notify, rec.Delivery.Action)
	if rec.Delivery.Reason != "" {
		fmt.Fprintf(w, " reason=%s", rec.Delivery.Reason)
	}
	_, _ = fmt.Fprintln(w)
}
