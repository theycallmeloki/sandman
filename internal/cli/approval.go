package cli

// Multi-stage promotion approval verbs. Request, inspect, approve, reject,
// cancel, or revoke durable approval requests. See
// docs/architecture/deployment-approvals-and-risk-gates.md.

import (
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/promotion"
)

func newPromoteApprovalCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "approval",
		Short:         "request, inspect, decide, cancel, or revoke promotion approvals",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.AddCommand(
		newPromoteApprovalRequestCmd(),
		newPromoteApprovalListCmd(),
		newPromoteApprovalShowCmd(),
		newPromoteApprovalDecideCmd("approve"),
		newPromoteApprovalDecideCmd("reject"),
		newPromoteApprovalCancelCmd(),
		newPromoteApprovalRevokeCmd(),
	)
	return cmd
}

func newPromoteApprovalRequestCmd() *cobra.Command {
	var action, to, promotionID, expectHead, expectPlan, policy, downstream, idemKey, overrideActor, overrideReason string
	var allowEmpty, asJSON bool
	cmd := &cobra.Command{
		Use:           "request [source]",
		Short:         "create a durable approval request bound to the exact plan snapshot",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(to) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: --to <destination> is required"), false)
				}
				if action == "" {
					action = promotion.ActionPromote
				}
				if action != promotion.ActionPromote && action != promotion.ActionRollback {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: --action must be promote or rollback"), false)
				}
				source := ""
				if len(args) == 1 {
					source = args[0]
				}
				if action == promotion.ActionPromote {
					if strings.TrimSpace(source) == "" {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: source is required for promote"), false)
					}
					if _, err := promotion.ParseSourceRef(source); err != nil {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: %w", err), false)
					}
					if promotionID != "" {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: --promotion is only valid for rollback"), false)
					}
				} else {
					if strings.TrimSpace(source) != "" {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: source is not valid for rollback"), false)
					}
					if promotionID != "" && !validPromotionRecordID(promotionID) {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: --promotion must be a promo- promotion record id"), false)
					}
				}
				if _, err := promotion.ParseDestinationRef(to); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: %w", err), false)
				}
				if strings.TrimSpace(expectHead) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: --expect-head <commit> is required"), false)
				}
				if !validPromotionCommitPin(expectHead) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: --expect-head must be a 16-hex commit id"), false)
				}
				if expectPlan != "" && !validPromotionPlanHashPin(expectPlan) {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: --expect-plan must be a 64-hex lowercase SHA-256 plan hash"), false)
				}
				normalizedPolicy, err := promotion.NormalizeValidationPolicy(policy)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: %w", err), false)
				}
				normalizedDownstream, err := promotion.NormalizeDownstreamPolicy(downstream)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: %w", err), false)
				}
				if action != promotion.ActionRollback && normalizedDownstream != promotion.DownstreamNone {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: --downstream is only valid for rollback"), false)
				}
				override, oerr := promotionOverrideFlag(overrideActor, overrideReason)
				if oerr != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: %w", oerr), false)
				}
				if override != nil && action != promotion.ActionPromote {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: override is only valid for promote"), false)
				}
				key := idemKey
				if key == "" {
					key, err = generatePromotionIdempotencyKey()
					if err != nil {
						return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0, fmt.Errorf("promote approval request: generate idempotency key: %w", err), false)
					}
				} else if err := promotion.ValidateIdempotencyKey(key); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval request: %w", err), false)
				}
				res, err := cliClient().CreateApproval(client.ApprovalCreateRequest{
					Action:                  action,
					Source:                  source,
					Destination:             to,
					PromotionID:             promotionID,
					ValidationPolicy:        normalizedPolicy,
					DownstreamPolicy:        normalizedDownstream,
					AllowEmpty:              allowEmpty,
					Override:                override,
					ExpectedDestinationHead: strings.ToLower(expectHead),
					ExpectedPlanHash:        expectPlan,
					IdempotencyKey:          key,
				})
				if err != nil {
					return failPromotionRequestWithKey(cmd, asJSON, "promote approval request", err, key)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ApprovalSchemaVersion, res)
				}
				printApprovalRecord(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&action, "action", promotion.ActionPromote, "transition action: promote or rollback")
	cmd.Flags().StringVar(&to, "to", "", "destination ref (repo@branch, or bare branch in the source repo)")
	cmd.Flags().StringVar(&promotionID, "promotion", "", "rollback only: explicit promotion record id to roll back")
	cmd.Flags().StringVar(&expectHead, "expect-head", "", "required exact destination head commit bound by the request")
	cmd.Flags().StringVar(&expectPlan, "expect-plan", "", "optional exact reviewed plan hash pin")
	cmd.Flags().StringVar(&policy, "validation-policy", promotion.PolicyRequire, "validation policy: require or advisory")
	cmd.Flags().StringVar(&downstream, "downstream", promotion.DownstreamNone, "rollback downstream policy: none, recompute, or restore")
	cmd.Flags().BoolVar(&allowEmpty, "allow-empty", false, "explicitly allow an empty source revision")
	cmd.Flags().StringVar(&overrideActor, "override-actor", "", "explicit audited actor for exceptional promotion override")
	cmd.Flags().StringVar(&overrideReason, "override-reason", "", "explicit audited reason for exceptional promotion override")
	cmd.Flags().StringVar(&idemKey, "idempotency-key", "", "persistent approval request key; generated 32-hex when omitted")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable approval request JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newPromoteApprovalListCmd() *cobra.Command {
	var status, action, destination, workspace, environment string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list durable approval requests (newest first)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if limit < 1 || limit > 200 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval list: --limit must be between 1 and 200"), false)
				}
				res, err := cliClient().ListApprovals(status, action, destination, workspace, environment, limit)
				if err != nil {
					return failPromotionRequest(cmd, asJSON, "promote approval list", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ApprovalSchemaVersion, res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "approval requests: %d (truncated=%t)\n", len(res.Approvals), res.Truncated)
				for _, rec := range res.Approvals {
					fmt.Fprintf(cmd.OutOrStdout(), "  %s action=%s status=%s destination=%s expires=%s created=%s\n",
						rec.ID, rec.Action, rec.Status, rec.Destination.Ref, rec.ExpiresAt, rec.CreatedAt)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "filter by approval status")
	cmd.Flags().StringVar(&action, "action", "", "filter by action (promote or rollback)")
	cmd.Flags().StringVar(&destination, "destination", "", "filter by destination repo@branch")
	cmd.Flags().StringVar(&workspace, "workspace", "", "filter by workspace")
	cmd.Flags().StringVar(&environment, "environment", "", "filter by environment")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum records returned (1..200)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable approval list JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newPromoteApprovalShowCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "show <approval-id|idempotency-key>",
		Short:         "inspect a durable approval request and its stage decisions",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				var rec client.ApprovalRecord
				var err error
				if strings.HasPrefix(args[0], "approval-") {
					rec, err = cliClient().GetApproval(args[0])
				} else {
					if verr := promotion.ValidateIdempotencyKey(args[0]); verr != nil {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval show: %w", verr), false)
					}
					rec, err = cliClient().GetApprovalByKey(args[0])
				}
				if err != nil {
					return failPromotionRequest(cmd, asJSON, "promote approval show", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ApprovalSchemaVersion, rec)
				}
				printApprovalRecord(cmd.OutOrStdout(), rec)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable approval record JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newPromoteApprovalDecideCmd(decision string) *cobra.Command {
	var stage, reason, idemKey string
	var asJSON bool
	verb := "approve"
	if decision == "reject" {
		verb = "reject"
	}
	cmd := &cobra.Command{
		Use:           verb + " <approval-id>",
		Short:         verb + " one active approval stage as the authenticated approver",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(stage) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval %s: --stage <stage> is required", verb), false)
				}
				key := idemKey
				var err error
				if key == "" {
					key, err = generatePromotionIdempotencyKey()
					if err != nil {
						return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0, fmt.Errorf("promote approval %s: generate idempotency key: %w", verb, err), false)
					}
				} else if err := promotion.ValidateIdempotencyKey(key); err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval %s: %w", verb, err), false)
				}
				rec, err := cliClient().DecideApproval(args[0], client.ApprovalDecisionRequest{
					Stage:          stage,
					Decision:       decision,
					Reason:         reason,
					IdempotencyKey: key,
				})
				if err != nil {
					return failPromotionRequestWithKey(cmd, asJSON, "promote approval "+verb, err, key)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ApprovalSchemaVersion, rec)
				}
				printApprovalRecord(cmd.OutOrStdout(), rec)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&stage, "stage", "", "active approval stage id")
	cmd.Flags().StringVar(&reason, "reason", "", "bounded approval decision reason (redacted before persistence)")
	cmd.Flags().StringVar(&idemKey, "idempotency-key", "", "per-decision idempotency key; generated 32-hex when omitted")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable approval record JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newPromoteApprovalCancelCmd() *cobra.Command {
	var reason, idemKey string
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "cancel <approval-id>",
		Short:         "cancel a pending or approved request as requester or policy owner",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if idemKey != "" {
					if err := promotion.ValidateIdempotencyKey(idemKey); err != nil {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval cancel: %w", err), false)
					}
				}
				rec, err := cliClient().CancelApproval(args[0], client.ApprovalActionRequest{Reason: reason, IdempotencyKey: idemKey})
				if err != nil {
					return failPromotionRequestWithKey(cmd, asJSON, "promote approval cancel", err, idemKey)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ApprovalSchemaVersion, rec)
				}
				printApprovalRecord(cmd.OutOrStdout(), rec)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "bounded cancellation reason (redacted before persistence)")
	cmd.Flags().StringVar(&idemKey, "idempotency-key", "", "optional cancellation idempotency key")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable approval record JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newPromoteApprovalRevokeCmd() *cobra.Command {
	var reason, idemKey string
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "revoke <approval-id>",
		Short:         "revoke a pending or approved request as a policy owner",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if idemKey != "" {
					if err := promotion.ValidateIdempotencyKey(idemKey); err != nil {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("promote approval revoke: %w", err), false)
					}
				}
				rec, err := cliClient().RevokeApproval(args[0], client.ApprovalActionRequest{Reason: reason, IdempotencyKey: idemKey})
				if err != nil {
					return failPromotionRequestWithKey(cmd, asJSON, "promote approval revoke", err, idemKey)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.ApprovalSchemaVersion, rec)
				}
				printApprovalRecord(cmd.OutOrStdout(), rec)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "bounded revocation reason (redacted before persistence)")
	cmd.Flags().StringVar(&idemKey, "idempotency-key", "", "optional revocation idempotency key")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable approval record JSON document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func validPromotionApprovalID(s string) bool {
	if len(s) != len("approval-")+32 || !strings.HasPrefix(s, "approval-") || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s[len("approval-"):])
	return err == nil
}

func validPromotionApprovalHashPin(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func printApprovalRecord(w io.Writer, rec client.ApprovalRecord) {
	fmt.Fprintf(w, "approval: id=%s status=%s action=%s destination=%s replayed=%t\n",
		rec.ID, rec.Status, rec.Action, rec.Destination.Ref, rec.Replayed)
	fmt.Fprintf(w, "requester: %s kind=%s\n", rec.RequesterID, rec.RequesterKind)
	fmt.Fprintf(w, "plan: hash=%s policyHash=%s evidenceDigest=%s policySource=%s\n",
		rec.PlanHash, rec.PolicyHash, rec.EvidenceDigest, rec.PolicySource)
	fmt.Fprintf(w, "approval hash: %s\n", rec.ApprovalHash)
	fmt.Fprintf(w, "source: %s commit=%s result=%s rollbackOf=%s\n",
		rec.Source.Ref, rec.Source.Commit, rec.ResultRevision, rec.RollbackOf)
	fmt.Fprintf(w, "expected head: %s expires: %s created: %s\n", headLabel(rec.ExpectedDestinationHead), rec.ExpiresAt, rec.CreatedAt)
	if rec.StatusReason != "" {
		fmt.Fprintf(w, "status reason: %s\n", rec.StatusReason)
	}
	if rec.ConsumedBy != nil {
		fmt.Fprintf(w, "consumed by: promotion=%s requestHash=%s at=%s\n", rec.ConsumedBy.PromotionID, rec.ConsumedBy.RequestHash, rec.ConsumedAt)
	}
	if len(rec.RiskFindings) > 0 {
		_, _ = fmt.Fprintln(w, "risk findings:")
		for _, f := range rec.RiskFindings {
			fmt.Fprintf(w, "  - gate=%s action=%s outcome=%s", f.GateID, f.Action, f.Outcome)
			if f.Stage != "" {
				fmt.Fprintf(w, " stage=%s", f.Stage)
			}
			if f.Message != "" {
				fmt.Fprintf(w, " reason=%s", f.Message)
			}
			_, _ = fmt.Fprintln(w)
		}
	}
	_, _ = fmt.Fprintln(w, "stages:")
	for _, stage := range rec.Stages {
		fmt.Fprintf(w, "  - %s status=%s requiredApprovals=%d distinctFromRequester=%t distinctAcrossStages=%t decisions=%d\n",
			stage.ID, stage.Status, stage.RequiredApprovals, stage.DistinctFromRequester, stage.DistinctAcrossStages, len(stage.Decisions))
		for _, d := range stage.Decisions {
			fmt.Fprintf(w, "      %s by=%s kind=%s key=%s at=%s", d.Decision, d.Principal, d.PrincipalKind, d.IdempotencyKey, d.RecordedAt)
			if d.Reason != "" {
				fmt.Fprintf(w, " reason=%s", d.Reason)
			}
			_, _ = fmt.Fprintln(w)
		}
	}
}
