package contracts

import (
	"fmt"
	"sort"
	"strconv"
	"time"

	"sandman/client"
)

// ---- report construction ----

func unavailableReport(in Input) client.ContractReport {
	now := time.Now().UTC()
	if !in.EvaluationTime.IsZero() {
		now = in.EvaluationTime.UTC()
	}
	return client.ContractReport{
		SchemaVersion: 1,
		Contract:      in.ContractRef,
		Revision:      in.Revision,
		PathGlob:      in.PathGlob,
		Baseline:      nil,
		EvaluatedAt:   now.Format(time.RFC3339Nano),
		Outcome:       "unavailable",
		Checks:        []client.ContractCheckResult{},
		Findings:      []client.ContractFinding{},
		Metrics:       []client.ContractMetric{},
		Gaps:          []client.ContractGap{{Code: "evaluator_unavailable", Subject: "contract", Message: "contract document is unavailable"}},
		Complete:      false,
		Truncated:     false,
	}
}

func resolveFormatStatus(e *evaluator, findingsStart int, unavailable bool, selected int) string {
	formatFindings := 0
	for _, f := range e.findings[findingsStart:] {
		if f.Kind == "format" {
			formatFindings++
		}
	}
	status := "passed"
	if formatFindings > 0 {
		status = "failed"
	}
	if unavailable || e.hasGap("no_matching_files", "") || e.hasGap("format_unreadable", "") || e.hasGap("evaluation_truncated", "") {
		if status != "failed" {
			status = "unavailable"
		}
	}
	// Extension/dialect mismatches are format failures even if recorded above.
	if selected == 0 {
		status = "unavailable"
	}
	return status
}

func schemaStatusBeforeValidation(doc *client.DatasetContract, selected int, formatUnavailable, schemaUnavailable bool, recordCount int) string {
	if doc.Format.Type == "text" || doc.Format.Type == "image" || doc.Format.Type == "binary" || doc.Format.Type == "parquet" || doc.Format.Type == "arrow" {
		if doc.Schema == nil {
			return "skipped"
		}
		if schemaUnavailable {
			return "unavailable"
		}
		// Structured validation over text/image/binary is optional; no
		// record parser exists for these container types.
		return "skipped"
	}
	switch {
	case doc.Schema == nil:
		return "skipped"
	case selected == 0:
		return "unavailable"
	case formatUnavailable && recordCount == 0:
		return "unavailable"
	case schemaUnavailable:
		return "unavailable"
	default:
		return "passed"
	}
}

func resolveSchemaStatus(e *evaluator, findingsStart int, status string) string {
	if status == "unavailable" || status == "skipped" {
		return status
	}
	for _, f := range e.findings[findingsStart:] {
		if f.Kind == "schema" {
			return "failed"
		}
	}
	return status
}

func resolveCompatibilityStatus(e *evaluator, findingsStart int, status string, doc *client.DatasetContract) (string, int) {
	findings := 0
	for _, f := range e.findings[findingsStart:] {
		if f.Kind == "compatibility" {
			findings++
		}
	}
	if status == "" {
		switch {
		case e.hasGap("baseline_unavailable", "contract") && doc.Compatibility.Baseline != "" && doc.Compatibility.Baseline != "previous":
			status = "unavailable"
		case findings == 0:
			status = "passed"
		default:
			status = "failed"
			for _, f := range e.findings[findingsStart:] {
				if f.Kind == "compatibility" && f.Severity == "warning" {
					status = "warning"
				}
			}
		}
	}
	return status, findings
}

func resolveExpectationStatus(e *evaluator, findingsStart int, status string) (string, int) {
	findings := 0
	for _, f := range e.findings[findingsStart:] {
		if f.Kind == "expectation" {
			findings++
		}
	}
	if status == "" {
		if findings == 0 {
			status = "passed"
		} else {
			status = "warning"
			for _, f := range e.findings[findingsStart:] {
				if f.Kind == "expectation" && f.Severity == "breaking" {
					status = "failed"
				}
			}
		}
	}
	return status, findings
}

func resolveDriftStatus(e *evaluator, findingsStart int, status string, doc *client.DatasetContract) (string, int) {
	findings := 0
	hasBreaking := false
	for _, f := range e.findings[findingsStart:] {
		if f.Kind == "drift" {
			findings++
			if f.Severity == "breaking" {
				hasBreaking = true
			}
		}
	}
	if status == "" {
		switch {
		case e.hasGap("baseline_unavailable", "") && driftRequired(doc):
			status = "unavailable"
		case e.hasGap("baseline_unavailable", ""):
			status = "warning"
		case hasBreaking:
			status = "failed"
		case findings > 0:
			status = "warning"
		default:
			status = "passed"
		}
	}
	return status, findings
}

type reportCheckState struct {
	formatStatus        string
	schemaStatus        string
	compatibilityStatus string
	expectationStatus   string
	driftStatus         string
	compatibilityCount  int
	expectationCount    int
	driftCount          int
	selectedFiles       int
	records             int
}

func constructChecks(e *evaluator, doc *client.DatasetContract, s reportCheckState) []client.ContractCheckResult {
	required := requiredFamilies(doc.Quality)
	checks := []client.ContractCheckResult{
		checkResult("format", s.formatStatus, required["format"], countKind(e.findings, "format")),
		checkResult("schema", s.schemaStatus, required["schema"], countKind(e.findings, "schema")),
		checkResult("compatibility", s.compatibilityStatus, required["compatibility"], s.compatibilityCount),
		checkResult("expectations", s.expectationStatus, required["expectations"], s.expectationCount),
		checkResult("drift", s.driftStatus, required["drift"], s.driftCount),
	}
	// Non-required failures do not fail the overall report; they warn.
	for i := range checks {
		if !checks[i].Required && checks[i].Status == "failed" {
			checks[i].Status = "warning"
		}
	}
	checks[0].Summary = checkSummary(checks[0], s.selectedFiles, s.records)
	checks[1].Summary = checkSummary(checks[1], s.selectedFiles, s.records)
	checks[2].Summary = checkSummary(checks[2], 0, 0)
	checks[3].Summary = checkSummary(checks[3], s.records, 0)
	checks[4].Summary = checkSummary(checks[4], 0, 0)
	return checks
}

func resolveOutcome(e *evaluator, checks []client.ContractCheckResult) string {
	unavailable := false
	failed := false
	warned := false
	for _, c := range checks {
		switch c.Status {
		case "unavailable":
			if c.Required {
				unavailable = true
			} else {
				warned = true
			}
		case "failed":
			if c.Required {
				failed = true
			} else {
				warned = true
			}
		case "warning":
			warned = true
		}
	}
	if len(e.findings) > 0 {
		for _, f := range e.findings {
			if f.Severity == "breaking" && checkForKind(checks, f.Kind).Required {
				failed = true
			} else if f.Severity == "warning" || f.Severity == "breaking" {
				warned = true
			}
		}
	}
	switch {
	case e.hasGap("evaluation_truncated", "") || unavailable:
		return "unavailable"
	case failed:
		return "fail"
	case warned:
		return "warn"
	default:
		return "pass"
	}
}

func sortReportCollections(e *evaluator) {
	// Sort findings by severity rank, then kind/code/subject/message.
	rank := map[string]int{"breaking": 0, "warning": 1, "info": 2}
	sort.SliceStable(e.findings, func(i, j int) bool {
		a, b := e.findings[i], e.findings[j]
		if rank[a.Severity] != rank[b.Severity] {
			return rank[a.Severity] < rank[b.Severity]
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Subject != b.Subject {
			return a.Subject < b.Subject
		}
		return a.Message < b.Message
	})
	sort.SliceStable(e.metrics, func(i, j int) bool {
		a, b := e.metrics[i], e.metrics[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Field != b.Field {
			return a.Field < b.Field
		}
		return a.Kind < b.Kind
	})
	if e.findings == nil {
		e.findings = []client.ContractFinding{}
	}
	if e.gaps == nil {
		e.gaps = []client.ContractGap{}
	}
	if e.metrics == nil {
		e.metrics = []client.ContractMetric{}
	}
}

func reportBaseline(in Input) *client.ContractBaseline {
	if in.BaselineRevision != nil {
		rev := in.BaselineRevision.Revision
		return &client.ContractBaseline{Kind: "revision", Revision: &rev}
	}
	if in.BaselineContractRef != nil && in.BaselineContract != nil {
		cref := *in.BaselineContractRef
		return &client.ContractBaseline{Kind: "contract", Contract: &cref}
	}
	return nil
}

func reportEvaluationKey(in Input) string {
	options := ""
	if !in.EvaluationTime.IsZero() {
		options = "evaluationTime=" + in.EvaluationTime.UTC().Format(time.RFC3339Nano)
	}
	baselineIdentity := "none"
	if in.BaselineRevision != nil {
		baselineIdentity = "revision:" + in.BaselineRevision.Revision.Repo + "@" + in.BaselineRevision.Revision.Commit
	}
	if in.BaselineContractRef != nil {
		baselineIdentity += "|contract:" + in.BaselineContractRef.Name + "@" + strconv.Itoa(in.BaselineContractRef.Version) + ":" + in.BaselineContractRef.Hash
	}
	return EvaluationKey(KeyInput{
		ContractHash:   in.ContractRef.Hash,
		RevisionCommit: in.Revision.Commit,
		PathGlob:       in.PathGlob,
		Baseline:       baselineIdentity,
		Options:        options,
	})
}

func constructReport(in Input, now time.Time, e *evaluator, checks []client.ContractCheckResult, outcome string, profile *client.ContractProfile) client.ContractReport {
	sortReportCollections(e)
	return client.ContractReport{
		SchemaVersion: 1,
		Contract:      in.ContractRef,
		Revision:      in.Revision,
		PathGlob:      in.PathGlob,
		Baseline:      reportBaseline(in),
		EvaluatedAt:   now.Format(time.RFC3339Nano),
		EvaluationKey: reportEvaluationKey(in),
		Outcome:       outcome,
		Checks:        checks,
		Findings:      e.findings,
		Metrics:       e.metrics,
		Profile:       profile,
		Gaps:          e.gaps,
		Complete:      len(e.gaps) == 0 && !e.truncated,
		Truncated:     e.truncated,
	}
}

// ---- shared helpers ----

func requiredFamilies(q *client.ContractQuality) map[string]bool {
	out := map[string]bool{}
	if q != nil && len(q.Required) > 0 {
		for _, r := range q.Required {
			out[r] = true
		}
		return out
	}
	for _, r := range []string{"format", "schema", "compatibility", "expectations"} {
		out[r] = true
	}
	return out
}

func checkResult(kind, status string, required bool, findings int) client.ContractCheckResult {
	return client.ContractCheckResult{Kind: kind, Status: status, Required: required, Findings: findings}
}

func checkSummary(c client.ContractCheckResult, a, b int) string {
	return fmt.Sprintf("%s %s (findings=%d)", c.Kind, c.Status, c.Findings)
}

func countKind(findings []client.ContractFinding, kind string) int {
	n := 0
	for _, f := range findings {
		if f.Kind == kind {
			n++
		}
	}
	return n
}

func checkForKind(checks []client.ContractCheckResult, kind string) client.ContractCheckResult {
	want := kind
	if kind == "expectation" {
		want = "expectations"
	}
	for _, c := range checks {
		if c.Kind == want {
			return c
		}
	}
	return client.ContractCheckResult{}
}
