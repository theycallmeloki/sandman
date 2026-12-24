package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"sandman/client"
)

// Bounded user-facing rendering of the incremental execution/cache
// explanation. --json is authoritative and carries every server-returned
// entry; human output stays bounded so a large job cannot flood a terminal.
const (
	incrementalCLIDatumLimit = 20
	incrementalCLIGapLimit   = 20
)

// supportedJobIncremental keeps only the incremental explanation schema the
// CLI understands; unsupported future versions and absent blocks render as
// unavailable rather than being guessed.
func supportedJobIncremental(r *client.JobIncremental) *client.JobIncremental {
	if r == nil || r.SchemaVersion != client.IncrementalSchemaVersion {
		return nil
	}
	return r
}

func incrementalNullableUint(v *uint64) string {
	if v == nil {
		return "null"
	}
	return strconv.FormatUint(*v, 10)
}

func incrementalReasonText(counts []client.IncrementalReasonCount) string {
	if len(counts) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(counts))
	for _, c := range counts {
		parts = append(parts, fmt.Sprintf("%s=%d", c.Code, c.Count))
	}
	return strings.Join(parts, ", ")
}

func incrementalEvidenceText(evidence []client.IncrementalEvidence) string {
	if len(evidence) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(evidence))
	for _, ev := range evidence {
		item := ev.Kind + ":" + ev.ID
		if ev.Target != "" {
			item += "@" + ev.Target
		}
		parts = append(parts, item)
	}
	return strings.Join(parts, ", ")
}

// incrementalDecisionRenderSuffix labels the recorded observed decision
// separately from supplementary inferred related history so human output
// never presents reconstructed history as an observed fact.
func incrementalDecisionRenderSuffix(d client.IncrementalDatum) string {
	var b strings.Builder
	if d.ObservedDecision != nil {
		b.WriteString(fmt.Sprintf(" decision=observed(recorded=%t reason=%s source=%s",
			d.ObservedDecision.Recorded, d.ObservedDecision.Reason, d.ObservedDecision.Source))
		if d.ObservedDecision.PriorJobID != "" {
			b.WriteString(" priorJob=" + d.ObservedDecision.PriorJobID)
		}
		if d.ObservedDecision.PreviousOutcome != "" {
			b.WriteString(" previousOutcome=" + d.ObservedDecision.PreviousOutcome)
		}
		if d.ObservedDecision.PreviousOutputCommit != "" {
			b.WriteString(" previousOutputCommit=" + d.ObservedDecision.PreviousOutputCommit)
		}
		if len(d.ObservedDecision.MismatchFields) > 0 {
			b.WriteString(" mismatch=" + strings.Join(d.ObservedDecision.MismatchFields, ","))
		}
		b.WriteString(")")
	} else {
		b.WriteString(" decision=not_recorded")
	}
	if d.RelatedHistory != nil {
		b.WriteString(fmt.Sprintf(" relatedHistory=inferred(job=%s", d.RelatedHistory.JobID))
		if d.RelatedHistory.Outcome != "" {
			b.WriteString(" outcome=" + d.RelatedHistory.Outcome)
		}
		if d.RelatedHistory.OutputCommit != "" {
			b.WriteString(" outputCommit=" + d.RelatedHistory.OutputCommit)
		}
		b.WriteString(")")
	}
	return b.String()
}

func incrementalDatumLine(d client.IncrementalDatum) string {
	line := fmt.Sprintf("    - datum %s outcome=%s reason=%s source=%s provenance=%s",
		d.DatumID, d.Outcome, d.ReasonCode, d.Source, d.Provenance)
	if d.InputHash != "" {
		line += " inputHash=" + d.InputHash
	}
	if d.PreviousJobID != "" {
		line += " previousJob=" + d.PreviousJobID
	}
	if d.PreviousOutcome != "" {
		line += " previousOutcome=" + d.PreviousOutcome
	}
	if d.PreviousOutputCommit != "" {
		line += " previousOutputCommit=" + d.PreviousOutputCommit
	}
	if d.CarriedFromJob != "" {
		line += " carriedFrom=" + d.CarriedFromJob
		if d.CarriedFromOutputCommit != "" {
			line += "@" + d.CarriedFromOutputCommit
		}
	}
	if len(d.MismatchFields) > 0 {
		line += " mismatch=" + strings.Join(d.MismatchFields, ",")
	}
	line += " evidence=" + incrementalEvidenceText(d.Evidence)
	line += incrementalDecisionRenderSuffix(d)
	return line
}

func printJobIncremental(w io.Writer, r *client.JobIncremental) {
	r = supportedJobIncremental(r)
	if r == nil {
		return
	}
	explainPrintln(w, "incremental:")
	explainPrintln(w, redactText(fmt.Sprintf("  available: %t complete: %t datumsTruncated: %t",
		r.Available, r.Complete, r.DatumsTruncated)))
	explainPrintln(w, fmt.Sprintf("  history: scanTruncated=%t scanUsed=%t scanNotNeeded=%t recordsRead=%d",
		r.HistoryScanTruncated, r.HistoryScanUsed, r.HistoryScanNotNeeded, r.HistoryScanRecordsRead))

	policy := "  cache policy: mode=" + r.CachePolicy.Mode
	if r.CachePolicy.Namespace != "" {
		policy += " namespace=" + r.CachePolicy.Namespace
	}
	explainPrintln(w, redactText(policy))

	id := r.ExecutionIdentity
	explainPrintln(w, redactText(fmt.Sprintf("  execution identity: pipelineVersion=%d specCommit=%s transformHash=%s imageDigest=%s execConfigHash=%s complete=%t",
		id.PipelineVersion, id.SpecCommit, id.TransformHash, id.ImageDigest, id.ExecConfigHash, id.Complete)))

	c := r.Counts
	explainPrintln(w, fmt.Sprintf("  counts: total=%d processed=%d recovered=%d failed=%d skipped=%d remaining=%d",
		c.Total, c.Processed, c.Recovered, c.Failed, c.Skipped, c.Remaining))
	explainPrintln(w, redactText("  by reason: "+incrementalReasonText(c.ByReason)))

	tc := r.TransferCache
	explainPrintln(w, redactText(fmt.Sprintf("  transfer cache: available=%t known=%t source=%s hits=%s misses=%s bytesSaved=%s corruptions=%s evictions=%s",
		tc.Available, tc.Known, tc.Source,
		incrementalNullableUint(tc.Hits), incrementalNullableUint(tc.Misses),
		incrementalNullableUint(tc.BytesSaved), incrementalNullableUint(tc.Corruptions),
		incrementalNullableUint(tc.Evictions))))
	for _, gap := range tc.Gaps {
		explainPrintln(w, redactText(fmt.Sprintf("    - %s %s: %s", gap.Code, gap.Subject, gap.Message)))
	}

	if !r.Available {
		explainPrintln(w, "  unavailable: no per-datum incremental evidence; reasons are not guessed")
	}

	if len(r.Gaps) == 0 {
		explainPrintln(w, "  gaps: (none)")
	} else {
		shown := len(r.Gaps)
		if shown > incrementalCLIGapLimit {
			shown = incrementalCLIGapLimit
		}
		fmt.Fprintf(w, "  gaps: %d\n", len(r.Gaps))
		for _, gap := range r.Gaps[:shown] {
			explainPrintln(w, redactText(fmt.Sprintf("    - %s %s: %s", gap.Code, gap.Subject, gap.Message)))
		}
		if shown < len(r.Gaps) {
			fmt.Fprintf(w, "  note: showing first %d of %d gaps; use --json for all\n", shown, len(r.Gaps))
		}
	}

	if len(r.Datums) == 0 {
		explainPrintln(w, "  datum explanations: (none)")
	} else {
		shown := len(r.Datums)
		if shown > incrementalCLIDatumLimit {
			shown = incrementalCLIDatumLimit
		}
		fmt.Fprintf(w, "  datum explanations: showing %d of %d\n", shown, len(r.Datums))
		for _, d := range r.Datums[:shown] {
			explainPrintln(w, redactText(incrementalDatumLine(d)))
		}
		if shown < len(r.Datums) {
			fmt.Fprintf(w, "  note: showing first %d of %d datum explanations; use --json for all\n", shown, len(r.Datums))
		}
	}
	if r.DatumsTruncated {
		explainPrintln(w, "  note: datum explanations were truncated by the daemon; counts cover all datums")
	}
	if !r.Complete {
		explainPrintln(w, "  note: incremental explanation is incomplete; see gaps above")
	}
}

// printDatumIncremental renders one datum's incremental reason for
// `sandman datum inspect`; the authoritative per-datum JSON is emitted raw
// by --json.
func printDatumIncremental(w io.Writer, d *client.IncrementalDatum) {
	if d == nil {
		return
	}
	line := fmt.Sprintf("  incremental: outcome=%s reason=%s source=%s provenance=%s",
		d.Outcome, d.ReasonCode, d.Source, d.Provenance)
	if d.InputHash != "" {
		line += " inputHash=" + d.InputHash
	}
	if d.PreviousJobID != "" {
		line += " previousJob=" + d.PreviousJobID
	}
	if d.PreviousOutcome != "" {
		line += " previousOutcome=" + d.PreviousOutcome
	}
	if d.PreviousOutputCommit != "" {
		line += " previousOutputCommit=" + d.PreviousOutputCommit
	}
	if d.CarriedFromJob != "" {
		line += " carriedFrom=" + d.CarriedFromJob
		if d.CarriedFromOutputCommit != "" {
			line += "@" + d.CarriedFromOutputCommit
		}
	}
	if len(d.MismatchFields) > 0 {
		line += " mismatch=" + strings.Join(d.MismatchFields, ",")
	}
	line += incrementalDecisionRenderSuffix(*d)
	explainPrintln(w, redactText(line))
	explainPrintln(w, redactText("    evidence: "+incrementalEvidenceText(d.Evidence)))
}
