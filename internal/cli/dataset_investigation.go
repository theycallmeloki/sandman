package cli

// `sandman investigate` is the read-only CLI view over the dataset
// investigation journey (GET /api/v1/datasets/journey). It renders the
// fixed nine stages with their closed status, counts, reasons, gaps,
// evidence targets, and console navigation links, or emits the versioned
// journey document with --json. It never mutates state.

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

const (
	cliJourneyDefaultJobsLimit        = 100
	cliJourneyDefaultEvaluationsLimit = 20
	cliJourneyDefaultMaxFiles         = 50
	cliJourneyDefaultMaxRows          = 500
	cliJourneyDefaultMaxBytes         = 1048576
)

func newDatasetInvestigateCmd() *cobra.Command {
	var asJSON bool
	var incidentOnly bool
	var detailed bool
	var base, destination, destinationCommit, job, pipeline, snapshot string
	var jobsLimit, evaluationsLimit, maxFiles, maxRows, maxBytes int
	cmd := &cobra.Command{
		Use:   "investigate <repo@rev>",
		Short: "show the read-only nine-stage dataset investigation journey for a revision",
		Long: `Show the bounded, read-only dataset investigation journey for one
resolved revision: nine fixed stages (dataset, revision, job, inputs,
pipeline, quality, comparison, promotion, recovery_rollback) with closed
statuses (blocked, unknown, not_applicable, attention, ok), counts,
structured reasons, explicit gaps, read-only evidence targets, and console
navigation links. Nothing is mutated and missing evidence is never reported
as ok.

The revision argument is repo@rev (a plain repo means its master branch).
Use --base for an explicit same-repository comparison base, --destination
to select the promotion destination, and --job/--pipeline to focus related
work. Every stage lists its gaps and truncation; the top-level complete flag
is true only when no stage reported a gap or truncation. Bounds follow the
journey API defaults and caps; 0 selects the server default.

Default human output is concise: the summary (headline outcome, what happened,
why, data changed, trust/quality, three-question execution/promotion/evidence
answers, evidence-backed next steps), the reproducible pinned route, CLI
command, findings snapshot, separate live destination observation, and one
compact line per stage. --detail adds the navigation/focus/base/destination
identity, full per-stage counts/reasons/gaps/evidence/links, and the copyable
incident investigation summary; --incident prints only that copyable incident
summary text. --snapshot verifies a shared findings snapshot digest without
rejecting a mismatch, and --destination-commit reports live destination
movement against the captured head.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				checks := []struct {
					name  string
					value int
				}{
					{"--jobs-limit", jobsLimit},
					{"--evaluations-limit", evaluationsLimit},
					{"--max-files", maxFiles},
					{"--max-rows", maxRows},
					{"--max-bytes", maxBytes},
				}
				for _, c := range checks {
					if c.value < 0 {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("investigate: %s must not be negative", c.name), false)
					}
				}
				repo, ref, err := parseDatasetRevisionArg(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("investigate: %w", err), false)
				}
				res, err := cliClient().DatasetJourney(client.DatasetJourneyQuery{
					Repo:              repo,
					Ref:               ref,
					Base:              strings.TrimSpace(base),
					Destination:       strings.TrimSpace(destination),
					DestinationCommit: strings.TrimSpace(destinationCommit),
					Job:               strings.TrimSpace(job),
					Pipeline:          strings.TrimSpace(pipeline),
					Snapshot:          strings.TrimSpace(snapshot),
					JobsLimit:         jobsLimit,
					EvaluationsLimit:  evaluationsLimit,
					MaxFiles:          maxFiles,
					MaxRows:           maxRows,
					MaxBytes:          maxBytes,
				})
				if err != nil {
					return fmt.Errorf("investigate: %w", err)
				}
				supplementJourneyConnection(&res, addr)
				supplementJourneyIncident(&res, addr)
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.DatasetJourneySchemaVersion, res)
				}
				if incidentOnly {
					if res.IncidentSummary == nil || strings.TrimSpace(res.IncidentSummary.Text) == "" {
						return fmt.Errorf("investigate: incident summary is unavailable")
					}
					_, _ = io.WriteString(cmd.OutOrStdout(), redactText(strings.TrimRight(res.IncidentSummary.Text, "\n"))+"\n")
					return nil
				}
				if detailed {
					printDatasetJourney(cmd.OutOrStdout(), res)
				} else {
					printDatasetJourneyConcise(cmd.OutOrStdout(), res)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON investigation journey document")
	cmd.Flags().BoolVar(&incidentOnly, "incident", false, "print only the copyable incident investigation summary text")
	cmd.Flags().BoolVar(&detailed, "detail", false, "include navigation/focus identity, full stage details, and the copyable incident summary")
	cmd.Flags().StringVar(&base, "base", "", "same-repository base revision to compare against")
	cmd.Flags().StringVar(&destination, "destination", "", "promotion destination (<repo>@<branch> or branch)")
	cmd.Flags().StringVar(&destinationCommit, "destination-commit", "", "expected destination branch head commit for live destination change indication")
	cmd.Flags().StringVar(&job, "job", "", "producer or output-commit job to focus")
	cmd.Flags().StringVar(&pipeline, "pipeline", "", "related pipeline to focus")
	cmd.Flags().StringVar(&snapshot, "snapshot", "", "expected findings snapshot digest to verify against the pinned investigation")
	cmd.Flags().IntVar(&jobsLimit, "jobs-limit", cliJourneyDefaultJobsLimit, "maximum producer/consumer jobs inspected (0 uses the server default; capped at 1000)")
	cmd.Flags().IntVar(&evaluationsLimit, "evaluations-limit", cliJourneyDefaultEvaluationsLimit, "maximum contract evaluations inspected (0 uses the server default; capped at 100)")
	cmd.Flags().IntVar(&maxFiles, "max-files", cliJourneyDefaultMaxFiles, "maximum files sampled for derived evidence (0 uses the server default; capped at 200)")
	cmd.Flags().IntVar(&maxRows, "max-rows", cliJourneyDefaultMaxRows, "maximum rows sampled for derived evidence (0 uses the server default; capped at 5000)")
	cmd.Flags().IntVar(&maxBytes, "max-bytes", cliJourneyDefaultMaxBytes, "maximum bytes read for derived evidence (0 uses the server default; capped at 8388608)")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

// journeyConnectionAddrCLI sanitizes the effective CLI control-plane address
// into a credential-free --addr supplement; it never includes auth material.
func journeyConnectionAddrCLI(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 255 {
		return ""
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') &&
			!strings.ContainsRune(".-:[]_", r) {
			return ""
		}
	}
	return s
}

// supplementJourneyConnection appends the CLI's effective --addr to the
// server-owned canonical reproducible command (replacing any prior trailing
// --addr) so copied commands target the same control plane without
// credentials. It is a no-op when no safe address is known.
func supplementJourneyConnection(res *client.DatasetJourney, effectiveAddr string) {
	if res == nil || res.Reproducible == nil {
		return
	}
	addr := journeyConnectionAddrCLI(effectiveAddr)
	if addr == "" {
		return
	}
	cmd := strings.TrimSpace(res.Reproducible.CLICommand)
	if cmd == "" {
		return
	}
	for {
		idx := strings.Index(cmd, " --addr ")
		if idx < 0 {
			break
		}
		rest := cmd[idx+len(" --addr "):]
		end := strings.IndexAny(rest, " \t")
		if end < 0 {
			cmd = cmd[:idx]
			break
		}
		cmd = cmd[:idx] + rest[end:]
	}
	res.Reproducible.CLICommand = strings.TrimSpace(cmd) + " --addr " + addr
}

// journeyOriginFromCLIAddr converts a sanitized CLI control-plane address
// into a credential-free dashboard origin. The daemon serves the dashboard on
// the same port as the API; an unsafe/credentialed address yields "" so the
// incident summary keeps the relative route plus reproducible command.
func journeyOriginFromCLIAddr(raw string) string {
	addr := journeyConnectionAddrCLI(raw)
	if addr == "" {
		return ""
	}
	return "http://" + addr
}

func setJourneyIncidentLine(lines []string, prefix, replacement string) ([]string, bool) {
	for i, line := range lines {
		if strings.HasPrefix(line, prefix) {
			lines[i] = replacement
			return lines, true
		}
	}
	return lines, false
}

func removeJourneyIncidentLines(lines []string, prefix string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if !strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

// supplementJourneyIncident makes the copyable incident summary usable
// outside the browser: with a known safe dashboard origin the pinned route is
// made absolute; otherwise the relative route is kept and the reproducible CLI
// command is included alongside it. Credentials are never added.
func supplementJourneyIncident(res *client.DatasetJourney, effectiveAddr string) {
	if res == nil || res.IncidentSummary == nil || strings.TrimSpace(res.IncidentSummary.Text) == "" {
		return
	}
	route := ""
	command := ""
	if res.Reproducible != nil {
		route = strings.TrimSpace(res.Reproducible.Route)
		command = strings.TrimSpace(res.Reproducible.CLICommand)
	}
	if route == "" {
		return
	}
	origin := journeyOriginFromCLIAddr(effectiveAddr)
	link := route
	if origin != "" && !strings.HasPrefix(route, "http://") && !strings.HasPrefix(route, "https://") {
		link = origin + "/" + strings.TrimLeft(route, "/")
	}
	res.IncidentSummary.InvestigationLink = link
	lines := strings.Split(strings.TrimRight(res.IncidentSummary.Text, "\n"), "\n")
	lines, _ = setJourneyIncidentLine(lines, "Investigation link:", "Investigation link: "+link)
	if origin == "" && command != "" {
		res.IncidentSummary.InvestigationCommand = command
		if updated, ok := setJourneyIncidentLine(lines, "Investigation command:", "Investigation command: "+command); ok {
			lines = updated
		} else {
			linkAt := -1
			for i, line := range lines {
				if strings.HasPrefix(line, "Investigation link:") {
					linkAt = i
					break
				}
			}
			if linkAt >= 0 {
				lines = append(lines[:linkAt+1], append([]string{"Investigation command: " + command}, lines[linkAt+1:]...)...)
			} else {
				lines = append(lines, "Investigation command: "+command)
			}
		}
	} else if origin != "" {
		res.IncidentSummary.InvestigationCommand = ""
		lines = removeJourneyIncidentLines(lines, "Investigation command:")
	}
	res.IncidentSummary.Text = strings.Join(lines, "\n")
}

func printDatasetJourney(w io.Writer, r client.DatasetJourney) {
	var b strings.Builder
	renderDatasetJourney(&b, r)
	_, _ = io.WriteString(w, redactText(b.String()))
}

func printDatasetJourneyConcise(w io.Writer, r client.DatasetJourney) {
	var b strings.Builder
	renderDatasetJourneyConcise(&b, r)
	_, _ = io.WriteString(w, redactText(b.String()))
}

// renderDatasetJourneyConcise prints the default concise human view: the
// structured summary, reproducible identity, completeness line, and one
// compact line per stage. Detail, navigation identity, and the copyable
// incident summary stay available via --detail/--incident/--json.
func renderDatasetJourneyConcise(w io.Writer, r client.DatasetJourney) {
	fmt.Fprintf(w, "investigate: %s\n", cliRevisionLabel(r.Subject))
	if r.Summary != nil {
		renderDatasetJourneySummary(w, *r.Summary)
	}
	if r.Reproducible != nil {
		renderDatasetJourneyReproducible(w, *r.Reproducible)
	}
	renderDatasetJourneyFieldSemantics(w, r.FieldSemantics)
	counts := map[string]int{}
	for _, st := range r.Stages {
		counts[st.Status]++
	}
	fmt.Fprintf(w, "complete: %t truncated: %t gaps: %d stages: %d (ok=%d attention=%d unknown=%d not_applicable=%d blocked=%d)\n",
		r.Complete, r.Truncated, len(r.Gaps), len(r.Stages),
		counts[client.DatasetJourneyStatusOK], counts[client.DatasetJourneyStatusAttention],
		counts[client.DatasetJourneyStatusUnknown], counts[client.DatasetJourneyStatusNotApplicable],
		counts[client.DatasetJourneyStatusBlocked])
	for _, st := range r.Stages {
		fmt.Fprintf(w, "stage %s status=%s", st.Key, st.Status)
		if st.Truncated {
			fmt.Fprintf(w, " truncated=true")
		}
		if st.Summary != "" {
			fmt.Fprintf(w, " summary=%q", st.Summary)
		}
		if len(st.Reasons) > 0 {
			codes := make([]string, 0, len(st.Reasons))
			for _, reason := range st.Reasons {
				codes = append(codes, reason.Code)
			}
			fmt.Fprintf(w, " reasons=%s", strings.Join(codes, ","))
		}
		if len(st.Gaps) > 0 {
			codes := make([]string, 0, len(st.Gaps))
			for _, g := range st.Gaps {
				codes = append(codes, g.Code)
			}
			fmt.Fprintf(w, " gaps=%s", strings.Join(codes, ","))
		}
		fmt.Fprintf(w, "\n")
	}
}

func firstNonEmptyCLI(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func cliDestinationLabel(d *client.DatasetJourneyDestination) string {
	if d == nil {
		return ""
	}
	ref := strings.TrimSpace(d.Ref)
	if ref == "" {
		return d.Repo
	}
	if strings.Contains(ref, "@") || d.Repo == "" {
		return ref
	}
	return d.Repo + "@" + ref
}

func renderDatasetJourney(w io.Writer, r client.DatasetJourney) {
	fmt.Fprintf(w, "investigate: %s\n", cliRevisionLabel(r.Subject))
	if r.Summary != nil {
		renderDatasetJourneySummary(w, *r.Summary)
	}
	if r.Navigation != nil {
		nav := r.Navigation
		current := nav.CurrentHead
		if !nav.CurrentHeadAvailable {
			current = "unavailable"
		}
		fmt.Fprintf(w, "navigation: requested=%s@%s subject=%s currentHead=%s comparisonBase=%s promotionDestination=%s destinationCommit=%s destinationHead=%s\n",
			nav.RequestedRepo, nav.RequestedRef, nav.SubjectCommit, current,
			firstNonEmptyCLI(nav.ComparisonBaseCommit, "none"),
			firstNonEmptyCLI(nav.PromotionDestination, "none"),
			firstNonEmptyCLI(nav.PromotionDestinationCommit, "none"),
			firstNonEmptyCLI(nav.PromotionDestinationHead, "unavailable"))
	}
	focus := "stage=" + r.Focus.Stage
	if r.Focus.JobID != "" {
		focus += " job=" + r.Focus.JobID
	}
	if r.Focus.Pipeline != "" {
		focus += " pipeline=" + r.Focus.Pipeline
	}
	if !r.Focus.Available {
		focus += " available=false"
		if r.Focus.Historical {
			focus += " historical=true"
		}
		if r.Focus.UnavailableReason != "" {
			focus += fmt.Sprintf(" reason=%q", r.Focus.UnavailableReason)
		}
	}
	fmt.Fprintf(w, "focus: %s\n", focus)
	baseLabel := "comparison base"
	if r.BaseRelationship != nil && strings.TrimSpace(r.BaseRelationship.Label) != "" {
		baseLabel = strings.ToLower(strings.TrimSpace(r.BaseRelationship.Label))
	}
	if r.Base != nil {
		fmt.Fprintf(w, "%s: %s\n", baseLabel, cliRevisionLabel(*r.Base))
	} else {
		fmt.Fprintf(w, "%s: none\n", baseLabel)
	}
	if r.Destination != nil {
		fmt.Fprintf(w, "destination: %s commit=%s\n", cliDestinationLabel(r.Destination), r.Destination.Commit)
	} else {
		fmt.Fprintf(w, "%s\n", "destination: none")
	}
	if r.Reproducible != nil {
		renderDatasetJourneyReproducible(w, *r.Reproducible)
	}
	renderDatasetJourneyFieldSemantics(w, r.FieldSemantics)
	if r.IncidentSummary != nil && strings.TrimSpace(r.IncidentSummary.Text) != "" {
		fmt.Fprintf(w, "incident_summary:\n")
		for _, line := range strings.Split(strings.TrimRight(r.IncidentSummary.Text, "\n"), "\n") {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
	counts := map[string]int{}
	for _, st := range r.Stages {
		counts[st.Status]++
	}
	fmt.Fprintf(w, "complete: %t truncated: %t gaps: %d stages: %d (ok=%d attention=%d unknown=%d not_applicable=%d blocked=%d)\n",
		r.Complete, r.Truncated, len(r.Gaps), len(r.Stages),
		counts[client.DatasetJourneyStatusOK], counts[client.DatasetJourneyStatusAttention],
		counts[client.DatasetJourneyStatusUnknown], counts[client.DatasetJourneyStatusNotApplicable],
		counts[client.DatasetJourneyStatusBlocked])
	for _, st := range r.Stages {
		fmt.Fprintf(w, "stage %s order=%d label=%q status=%s truncated=%t summary=%q\n",
			st.Key, st.Order, st.Label, st.Status, st.Truncated, st.Summary)
		if len(st.Counts) > 0 {
			keys := make([]string, 0, len(st.Counts))
			for k := range st.Counts {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf("%s=%d", k, st.Counts[k]))
			}
			fmt.Fprintf(w, "  counts: %s\n", strings.Join(parts, " "))
		}
		for _, reason := range st.Reasons {
			fmt.Fprintf(w, "  reason code=%s blocking=%t message=%q\n", reason.Code, reason.Blocking, reason.Message)
		}
		for _, g := range st.Gaps {
			fmt.Fprintf(w, "  gap code=%s subject=%s message=%q\n", g.Code, g.Subject, g.Message)
		}
		for _, ev := range st.Evidence {
			fmt.Fprintf(w, "  evidence kind=%s id=%s target=%s\n", ev.Kind, ev.ID, ev.Target)
		}
		for _, lk := range st.Links {
			mode := lk.Mode
			if mode == "" {
				mode = client.DatasetJourneyLinkModeSnapshot
			}
			fmt.Fprintf(w, "  link rel=%s mode=%s label=%q href=%s\n", lk.Rel, mode, lk.Label, lk.Href)
		}
	}
	if len(r.Gaps) > 0 {
		fmt.Fprintf(w, "%s\n", "gaps:")
		for _, g := range r.Gaps {
			fmt.Fprintf(w, "  - %s %s: %s\n", g.Code, g.Subject, g.Message)
		}
	}
}

func renderDatasetJourneySummary(w io.Writer, s client.DatasetJourneySummary) {
	fmt.Fprintf(w, "summary:\n")
	fmt.Fprintf(w, "  headline: %s\n", s.Headline)
	fmt.Fprintf(w, "  outcome: %s\n", s.Outcome)
	fmt.Fprintf(w, "  what_happened: %s\n", s.WhatHappened)
	if len(s.Why) > 0 {
		fmt.Fprintf(w, "%s\n", "  why:")
		for _, why := range s.Why {
			stage := why.Stage
			if stage == "" {
				stage = "journey"
			}
			fmt.Fprintf(w, "    - [%s] %s blocking=%t: %s\n", stage, why.Code, why.Blocking, why.Message)
		}
	}
	changed := s.DataChanged
	fmt.Fprintf(w, "  data_changed: available=%t changedFiles=%d files=%d bytes=%d base=%s message=%q\n",
		changed.Available, changed.ChangedFiles, changed.Files, changed.Bytes, firstNonEmptyCLI(changed.BaseCommit, "none"), changed.Message)
	trust := s.Trust
	fmt.Fprintf(w, "  trust_quality: complete=%t truncated=%t gaps=%d qualityStatus=%s qualityOutcome=%s message=%q\n",
		trust.Complete, trust.Truncated, trust.Gaps, trust.QualityStatus, firstNonEmptyCLI(trust.QualityOutcome, "unknown"), trust.Message)
	exec := s.Execution
	fmt.Fprintf(w, "  execution: status=%s succeeded=%t producers=%d succeededJobs=%d failedJobs=%d message=%q\n",
		firstNonEmptyCLI(exec.Status, "unknown"), exec.Succeeded, exec.Producers, exec.SucceededJobs, exec.FailedJobs, exec.Message)
	promo := s.Promotion
	fmt.Fprintf(w, "  promotion: status=%s destination=%s blocking=%d warnings=%d message=%q\n",
		firstNonEmptyCLI(promo.Status, "unknown"), firstNonEmptyCLI(promo.Destination, "none"), promo.Blocking, promo.Warnings, promo.Message)
	evidence := s.Evidence
	fmt.Fprintf(w, "  evidence: status=%s complete=%t truncated=%t gaps=%d qualityPolicyConfigured=%t costAvailable=%t message=%q\n",
		firstNonEmptyCLI(evidence.Status, "unknown"), evidence.Complete, evidence.Truncated, evidence.Gaps,
		evidence.QualityPolicyConfigured, evidence.CostAvailable, evidence.Message)
	if len(evidence.Items) > 0 {
		fmt.Fprintf(w, "%s\n", "    evidence_items:")
		for _, item := range evidence.Items {
			stage := item.Stage
			if stage == "" {
				stage = "journey"
			}
			fmt.Fprintf(w, "      - [%s] %s: %s (stage=%s)\n", item.Code, item.Label, item.Message, stage)
		}
	}
	if len(s.NextSteps) > 0 {
		fmt.Fprintf(w, "%s\n", "  next_steps:")
		for _, step := range s.NextSteps {
			fmt.Fprintf(w, "    - [%s] %s -> %s (stage=%s kind=%s mode=%s)\n",
				step.Rel, step.Label, step.Href, step.Stage, step.Kind, firstNonEmptyCLI(step.Mode, "link"))
		}
	}
}

// renderDatasetJourneyFieldSemantics renders bound contract field semantic
// metadata in a stable, escaped human-readable form. Every value is
// JSON-quoted so untrusted text (control characters, markup) cannot break
// the console layout; the caller applies credential redaction.
func renderDatasetJourneyFieldSemantics(w io.Writer, items []client.DatasetJourneyFieldSemantics) {
	if len(items) == 0 {
		return
	}
	quote := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	quoteList := func(v []string) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	fmt.Fprintln(w, "field_semantics:")
	for _, item := range items {
		fmt.Fprintf(w, "  %s column=%s", quote(item.Path), quote(item.Column))
		if c := item.Contract; c != nil {
			fmt.Fprintf(w, " contract=%s hash=%s", quote(fmt.Sprintf("%s@%d", c.Name, c.Version)), quote(c.Hash))
		}
		fmt.Fprintln(w)
		if item.Semantics == nil {
			continue
		}
		if a := item.Semantics.AIContext; a != nil {
			if a.Text != "" && a.Instructions == "" && len(a.Synonyms) == 0 && len(a.Examples) == 0 {
				fmt.Fprintf(w, "    ai_context: %s\n", quote(a.Text))
			} else {
				if a.Instructions != "" {
					fmt.Fprintf(w, "    instructions: %s\n", quote(a.Instructions))
				}
				if len(a.Synonyms) > 0 {
					fmt.Fprintf(w, "    synonyms: %s\n", quoteList(a.Synonyms))
				}
				if len(a.Examples) > 0 {
					fmt.Fprintf(w, "    examples: %s\n", quoteList(a.Examples))
				}
			}
		}
		if m := item.Semantics.ExtendedMetadata; m != nil {
			if m.DisplayName != "" {
				fmt.Fprintf(w, "    display_name: %s\n", quote(m.DisplayName))
			}
			if len(m.GroupLabels) > 0 {
				fmt.Fprintf(w, "    group_labels: %s\n", quoteList(m.GroupLabels))
			}
			if m.Hidden != nil {
				fmt.Fprintf(w, "    hidden: %t\n", *m.Hidden)
			}
			if m.DefaultAggregation != "" {
				fmt.Fprintf(w, "    default_aggregation: %s\n", quote(m.DefaultAggregation))
			}
			if m.DefaultTimeGranularity != "" {
				fmt.Fprintf(w, "    default_time_granularity: %s\n", quote(m.DefaultTimeGranularity))
			}
			if m.DesiredDirection != "" {
				fmt.Fprintf(w, "    desired_direction: %s\n", quote(m.DesiredDirection))
			}
		}
	}
}

func renderDatasetJourneyReproducible(w io.Writer, rep client.DatasetJourneyReproducible) {
	fmt.Fprintf(w, "reproducible:\n")
	fmt.Fprintf(w, "  route: %s\n", rep.Route)
	fmt.Fprintf(w, "  command: %s\n", rep.CLICommand)
	if rep.DestinationCommit != "" {
		fmt.Fprintf(w, "  destination_commit: %s\n", rep.DestinationCommit)
	}
	fmt.Fprintf(w, "  findings_snapshot: %s\n", rep.FindingsSnapshot)
	match := "not_requested"
	if rep.SnapshotMatch != nil {
		match = fmt.Sprintf("%t", *rep.SnapshotMatch)
	}
	fmt.Fprintf(w, "  snapshot_match: %s\n", match)
	if rep.LiveDestination != nil {
		head := rep.LiveDestination
		status := "unchanged"
		if !head.Available {
			status = "unavailable"
		} else if head.Moved || head.ChangedDuringRequest {
			status = "changed"
		}
		fmt.Fprintf(w, "  live_destination: %s@%s head=%s snapshot=%s status=%s available=%t moved=%t changedDuringRequest=%t\n",
			head.Repo, head.Branch, firstNonEmptyCLI(head.Commit, "unavailable"),
			firstNonEmptyCLI(head.SnapshotCommit, "none"), status, head.Available, head.Moved, head.ChangedDuringRequest)
	} else {
		fmt.Fprintf(w, "%s\n", "  live_destination: none")
	}
}
