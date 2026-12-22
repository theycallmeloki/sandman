package cli

import (
	"fmt"
	"io"
	"strings"

	"sandman/client"
)

func dispositionDiagnosticsPresent(d client.ProducerDispositionDiagnostics) bool {
	if d.Managed > 0 || d.Manual > 0 || d.Valid > 0 || d.Missing > 0 ||
		d.Unverified > 0 || d.Unreadable > 0 || d.Unsupported > 0 ||
		d.Conflict > 0 || d.Mismatch > 0 || d.LifecycleMismatch > 0 ||
		d.Dangling > 0 || d.Unknown > 0 || d.Complete > 0 || d.Partial > 0 ||
		d.Failed > 0 || d.Abandoned > 0 || len(d.Samples) > 0 || len(d.Remediations) > 0 {
		return true
	}
	return false
}

func dispositionDiagnosticsLabel(d client.ProducerDispositionDiagnostics) string {
	if !d.Known {
		return "unknown (diagnostics incomplete; inspect state permissions and run `sandman check --deep`)"
	}
	parts := []string{
		fmt.Sprintf("%d managed (%d complete, %d partial, %d failed, %d abandoned, %d unknown, %d missing, %d unverified)",
			d.Managed, d.Complete, d.Partial, d.Failed, d.Abandoned, d.Unknown, d.Missing, d.Unverified),
		fmt.Sprintf("%d manual/unmanaged (no disposition required)", d.Manual),
	}
	if d.Unreadable > 0 || d.Unsupported > 0 || d.Conflict > 0 || d.Mismatch > 0 || d.LifecycleMismatch > 0 || d.Dangling > 0 {
		parts = append(parts, fmt.Sprintf("unreadable=%d unsupported=%d conflict=%d mismatch=%d lifecycleMismatch=%d dangling=%d",
			d.Unreadable, d.Unsupported, d.Conflict, d.Mismatch, d.LifecycleMismatch, d.Dangling))
	}
	return strings.Join(parts, "; ")
}

// renderDispositionDiagnosticDetails prints bounded, already-redacted
// remediation hints and samples. It never reads state and never emits raw
// file contents, logs, secrets, or host paths.
func renderDispositionDiagnosticDetails(w io.Writer, d client.ProducerDispositionDiagnostics, indent string) {
	for _, rem := range d.Remediations {
		_, _ = fmt.Fprintf(w, "%sremediation [%s]: %s\n", indent, rem.Code, rem.Hint)
	}
	for _, s := range d.Samples {
		subject := ""
		if s.Repo != "" || s.OutputCommit != "" {
			subject = strings.Trim(s.Repo+"/"+s.OutputCommit, "/")
		}
		if s.JobID != "" {
			if subject != "" {
				subject += " "
			}
			subject += "job=" + s.JobID
		}
		if subject == "" {
			subject = "state"
		}
		if s.Path != "" {
			subject += " path=" + s.Path
		}
		_, _ = fmt.Fprintf(w, "%ssample [%s] %s: %s\n", indent, s.Severity, s.Code, subject)
	}
	if d.Truncated {
		_, _ = fmt.Fprintf(w, "%ssamples truncated; aggregate counts remain complete\n", indent)
	}
}
