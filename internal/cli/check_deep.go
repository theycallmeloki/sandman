package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

// ErrorCodeConsistency is the additive stable JSON error code emitted when a
// deep consistency check (or deep restore drill) finds violations or an
// incomplete bounded scan.
const ErrorCodeConsistency = "consistency_failed"

type checkDeepFlags struct {
	deep        bool
	repo        string
	job         string
	verifyBlobs bool
}

func validateCheckDeepFlags(c *cobra.Command, jsonMode bool, f checkDeepFlags) bool {
	if !f.deep {
		if f.repo != "" || f.job != "" || f.verifyBlobs {
			abortProduct(c, jsonMode, ErrorCodeUsage, 2, 0,
				"check: --repo, --job, and --verify-blobs require --deep")
			return false
		}
		return true
	}
	if f.repo != "" && f.job != "" {
		abortProduct(c, jsonMode, ErrorCodeUsage, 2, 0,
			"check: --repo and --job are mutually exclusive")
		return false
	}
	return true
}

func runCheckDeepCommand(c *cobra.Command, f checkDeepFlags, jsonMode bool) {
	req := client.DeepCheckRequest{Repo: f.repo, Job: f.job, VerifyBlobs: f.verifyBlobs}
	rep, err := cliClient().CheckDeep(req)
	if err != nil {
		abortProductErr(c, "check", err, "", jsonMode)
		return
	}
	if jsonMode {
		if err := writeVersionedJSON(c.OutOrStdout(), client.DeepCheckSchemaVersion, rep); err != nil {
			abortProduct(c, true, ErrorCodeOperation, 1, 0, "check: encode JSON report: "+err.Error())
			return
		}
	} else {
		renderDeepCheckHuman(c.OutOrStdout(), rep)
	}
	if rep.Status == "failed" {
		abortProduct(c, jsonMode, ErrorCodeConsistency, 1, 0,
			fmt.Sprintf("deep check failed: %d violation(s)", rep.Summary.Violations))
	}
}

func renderDeepCheckHuman(w io.Writer, rep client.DeepCheckReport) {
	scope := "full"
	if rep.Scope.Repo != "" {
		scope = "repo=" + rep.Scope.Repo
	} else if rep.Scope.Job != "" {
		scope = "job=" + rep.Scope.Job
	}
	_, _ = fmt.Fprintf(w, "deep check: status=%s mode=%s scope=%s complete=%t truncated=%t\n",
		rep.Status, rep.Mode, scope, rep.Complete, rep.Truncated)
	if !rep.Complete {
		_, _ = fmt.Fprintf(w, "incomplete: scan bounds truncated the report; status is not clean\n")
	}
	if rep.Truncated {
		_, _ = fmt.Fprintf(w, "truncated: true\n")
	}
	_, _ = fmt.Fprintf(w, "summary: checks=%d failed=%d violations=%d warnings=%d allowed=%d nodes=%d edges=%d filesRead=%d bytesRead=%d durationMs=%d\n",
		rep.Summary.ChecksRun, rep.Summary.ChecksFailed, rep.Summary.Violations, rep.Summary.Warnings,
		rep.Summary.Allowed, rep.Summary.Nodes, rep.Summary.Edges, rep.Summary.FilesRead,
		rep.Summary.BytesRead, rep.Summary.DurationMs)
	if len(rep.Findings) == 0 {
		_, _ = fmt.Fprintf(w, "findings: none\n")
		return
	}
	_, _ = fmt.Fprintf(w, "findings: %d\n", len(rep.Findings))
	for _, f := range rep.Findings {
		rel := ""
		if len(f.Related) > 0 {
			rel = " related=[" + strings.Join(f.Related, ",") + "]"
		}
		_, _ = fmt.Fprintf(w, "  [%s] %s %s%s\n    %s\n", f.Severity, f.Code, f.Subject, rel, f.Message)
		if f.AllowedReason != "" {
			_, _ = fmt.Fprintf(w, "    allowedReason: %s\n", f.AllowedReason)
		}
		_, _ = fmt.Fprintf(w, "    remediation: %s — %s\n", f.Remediation.Code, f.Remediation.Hint)
	}
}
