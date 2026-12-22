package cli

import (
	"fmt"
	"io"
	"strings"

	"sandman/client"
)

// printRecoverySummary renders the shared recovery summary block in the
// required contract order: failure category/reason, counts, output state
// and lifecycle/publication, promotion status and reasons, preserved work,
// and suggested actions. Human formatting is presentation only; --json
// values are authoritative and are never derived from this text.
func supportedRecoverySummary(r *client.RecoverySummary) *client.RecoverySummary {
	if r == nil || r.SchemaVersion != client.RecoverySummarySchemaVersion {
		return nil
	}
	return r
}

func printRecoverySummary(w io.Writer, r *client.RecoverySummary) {
	r = supportedRecoverySummary(r)
	if r == nil {
		return
	}
	explainPrintln(w, "recovery:")

	failure := "  failure: " + r.Failure.Category
	if r.Failure.Reason != "" {
		failure += " — " + r.Failure.Reason
	}
	explainPrintln(w, redactText(failure))

	explainPrintln(w, fmt.Sprintf("  counts: total=%d processed=%d recovered=%d failed=%d skipped=%d remaining=%d",
		r.Counts.Total, r.Counts.Processed, r.Counts.Recovered, r.Counts.Failed, r.Counts.Skipped, r.Counts.Remaining))

	output := "  output: " + r.Output.State
	var outputParts []string
	if r.Output.Commit != "" {
		outputParts = append(outputParts, "commit="+r.Output.Commit)
	}
	if r.Output.Lifecycle != "" {
		outputParts = append(outputParts, "lifecycle="+r.Output.Lifecycle)
	}
	if r.Output.Publication != "" {
		outputParts = append(outputParts, "publication="+r.Output.Publication)
	}
	if len(outputParts) > 0 {
		output += " (" + strings.Join(outputParts, " ") + ")"
	}
	explainPrintln(w, redactText(output))

	promotion := "  promotion: " + r.Promotion.Status
	switch r.Promotion.Status {
	case client.RecoveryPromotionBlocked:
		if codes := recoveryReasonCodes(r.Promotion.Reasons); codes != "" {
			promotion += " (" + codes + ")"
		}
	case client.RecoveryPromotionUnknown:
		promotion += " (blocked/not promotable; evidence unavailable)"
	case client.RecoveryPromotionAllowed:
		promotion += " (revision-level eligibility under default require; run sandman promote plan for destination checks)"
	case client.RecoveryPromotionNotApplicable:
		promotion += " (no output revision)"
	}
	explainPrintln(w, redactText(promotion))
	for _, reason := range r.Promotion.Reasons {
		line := "    - " + reason.Code
		if reason.Message != "" {
			line += ": " + reason.Message
		}
		explainPrintln(w, redactText(line))
	}
	for _, warning := range r.Promotion.Warnings {
		line := "    - warning " + warning.Code
		if warning.Message != "" {
			line += ": " + warning.Message
		}
		explainPrintln(w, redactText(line))
	}

	preservedParts := []string{fmt.Sprintf("successfulDatums=%d", r.Preserved.SuccessfulDatums)}
	if r.Preserved.OutputCommit != "" {
		lifecycle := r.Preserved.OutputLifecycle
		if lifecycle == "" {
			lifecycle = "unknown"
		}
		preservedParts = append(preservedParts, fmt.Sprintf("output=%s (%s)", r.Preserved.OutputCommit, lifecycle))
	}
	if q := r.Preserved.Quarantine; q != nil {
		dest := strings.TrimSpace(q.Repository)
		if q.Branch != "" {
			dest += "@" + q.Branch
		}
		if q.PathPrefix != "" {
			dest += ":" + q.PathPrefix
		}
		part := "quarantine=" + dest
		if q.Commit != "" {
			part += " (commit=" + q.Commit + ")"
		}
		if q.Error != "" {
			part += " error=" + q.Error
		}
		preservedParts = append(preservedParts, part)
	}
	if r.Preserved.ManifestID != "" {
		preservedParts = append(preservedParts, "manifest="+r.Preserved.ManifestID)
	}
	if r.Preserved.LogsAvailable {
		preservedParts = append(preservedParts, "logs=available")
	} else {
		preservedParts = append(preservedParts, "logs=unavailable")
	}
	explainPrintln(w, redactText("  preserved: "+strings.Join(preservedParts, " ")))

	if len(r.SuggestedActions) == 0 {
		explainPrintln(w, "  suggested actions: (none)")
		return
	}
	explainPrintln(w, "  suggested actions:")
	for _, action := range r.SuggestedActions {
		explainPrintln(w, redactText("    - "+action.Label+": "+action.Command))
		if action.Kind == client.RecoveryActionRetryFailed {
			explainPrintln(w, redactText("      warning: creates a new job on a replay branch; does not retry this job in place"))
		}
		if action.SafetyNote != "" {
			explainPrintln(w, redactText("      note: "+action.SafetyNote))
		}
	}
}

func recoveryReasonCodes(reasons []client.RecoveryReason) string {
	if len(reasons) == 0 {
		return ""
	}
	codes := make([]string, 0, len(reasons))
	for _, r := range reasons {
		if r.Code != "" {
			codes = append(codes, r.Code)
		}
	}
	return strings.Join(codes, ", ")
}
