package promotion

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"sandman/client"
)

func NormalizeGaps(gaps []client.PromotionGap) []client.PromotionGap {
	seen := map[string]bool{}
	out := make([]client.PromotionGap, 0, len(gaps))
	for _, g := range gaps {
		key := g.Item + "\x00" + g.ID + "\x00" + g.Pipeline + "\x00" + g.Reason
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Item != b.Item {
			return a.Item < b.Item
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		return a.Reason < b.Reason
	})
	return out
}

func NormalizeBlocking(blocking []client.PromotionBlocking) []client.PromotionBlocking {
	out := make([]client.PromotionBlocking, 0, len(blocking))
	for _, b := range blocking {
		if len(b.CheckIDs) > 0 {
			sorted := append([]string{}, b.CheckIDs...)
			sort.Strings(sorted)
			b.CheckIDs = sorted
		}
		if len(b.Reasons) > 0 {
			sorted := append([]string{}, b.Reasons...)
			sort.Strings(sorted)
			b.Reasons = sorted
		}
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

func NormalizeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func BoundReason(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	const maxReasonBytes = 512
	if len(s) <= maxReasonBytes {
		return s
	}
	cut := maxReasonBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

// PlanNotices combines policy checks with revision and destination diagnostics.
// Both actions must sort notices identically before the plan is hashed.
func PlanNotices(action, repo string, empty, allowEmpty bool, open []string, managed *client.PromotionManagedCommitDiagnostics, blocking []client.PromotionBlocking, warnings []string) ([]client.PromotionBlocking, []string) {
	subject, verb, change := "source", "promote", "expansion"
	if action == ActionRollback {
		subject, verb, change = "rollback", "restore", "rollback"
	}
	if empty {
		if allowEmpty {
			warnings = append(warnings, subject+" revision is empty and allowed by allowEmpty")
		} else {
			blocking = append(blocking, client.PromotionBlocking{Code: "source_empty", Message: subject + " revision is empty; pass allowEmpty to " + verb + " it"})
		}
	}
	if len(open) > 0 {
		warnings = append(warnings, fmt.Sprintf("destination branch has %d open commit(s): %s; finishing them after %s requires rebase", len(open), strings.Join(open, ", "), change))
	}
	if w := ManagedCommitWarning(repo, managed); w != "" {
		warnings = append(warnings, w)
	}
	return NormalizeBlocking(blocking), NormalizeStrings(warnings)
}

// NormalizeRecord fills nil record arrays with empty slices so the persisted
// on-disk JSON schema stays stable regardless of how the record was built.
func NormalizeRecord(rec *client.PromotionRecord) {
	if rec.Diff.Files == nil {
		rec.Diff.Files = []client.PromotionDiffFile{}
	}
	if rec.Provenance.RecordedProvenance == nil {
		rec.Provenance.RecordedProvenance = []string{}
	}
	if rec.Provenance.ProducerJobs == nil {
		rec.Provenance.ProducerJobs = []client.PromotionProducerJob{}
	}
	for i := range rec.Provenance.ProducerJobs {
		j := &rec.Provenance.ProducerJobs[i]
		if j.InputBindings == nil {
			j.InputBindings = []client.PromotionInputBinding{}
		}
		for k := range j.InputBindings {
			if j.InputBindings[k].Path == nil {
				j.InputBindings[k].Path = []int{}
			}
		}
		if j.InputCommits == nil {
			j.InputCommits = []string{}
		}
	}
	if rec.Provenance.Unavailable == nil {
		rec.Provenance.Unavailable = []client.PromotionGap{}
	}
	if rec.Validation.Checks == nil {
		rec.Validation.Checks = []client.PromotionCheck{}
	}
	if rec.Downstream == nil {
		rec.Downstream = []client.PromotionDownstreamEntry{}
	}
}
