package revision

import (
	"net/url"
	"sort"

	"sandman/client"
)

// NormalizeGaps sorts and deduplicates comparison gaps.
func NormalizeGaps(gaps []client.DatasetGap) []client.DatasetGap {
	seen := map[string]bool{}
	out := make([]client.DatasetGap, 0, len(gaps))
	for _, g := range gaps {
		if g.Code == "" && g.Subject == "" && g.Message == "" {
			continue
		}
		key := g.Code + "\x00" + g.Subject + "\x00" + g.Message
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		if out[i].Subject != out[j].Subject {
			return out[i].Subject < out[j].Subject
		}
		return out[i].Message < out[j].Message
	})
	return out
}

// NormalizeReasons sorts and deduplicates structured reasons.
func NormalizeReasons(in []client.RevisionComparisonReason) []client.RevisionComparisonReason {
	seen := map[string]bool{}
	out := make([]client.RevisionComparisonReason, 0, len(in))
	for _, r := range in {
		if r.Code == "" && r.Message == "" {
			continue
		}
		key := r.Code + "\x00" + r.Message
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

// NormalizeEvidence sorts and deduplicates pinned evidence references.
func NormalizeEvidence(in []client.RevisionComparisonEvidence) []client.RevisionComparisonEvidence {
	seen := map[string]bool{}
	out := make([]client.RevisionComparisonEvidence, 0, len(in))
	for _, e := range in {
		if e.Kind == "" || e.Target == "" {
			continue
		}
		key := e.Kind + "\x00" + e.ID + "\x00" + e.Target
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Target < out[j].Target
	})
	return out
}

// Evidence builds one evidence reference with deterministic query encoding.
func Evidence(kind, id, path string, values url.Values) client.RevisionComparisonEvidence {
	target := path
	if len(values) > 0 {
		target += "?" + values.Encode()
	}
	return client.RevisionComparisonEvidence{Kind: kind, ID: id, Target: target}
}

// AppendReason appends one reason to an answer envelope.
func AppendReason(ans *client.RevisionComparisonAnswer, code, message string) {
	ans.Reasons = append(ans.Reasons, client.RevisionComparisonReason{Code: code, Message: message})
}

// FinalizeAnswer normalizes reasons, evidence, and gaps and derives Complete.
func FinalizeAnswer(ans *client.RevisionComparisonAnswer) {
	ans.Reasons = NormalizeReasons(ans.Reasons)
	ans.Evidence = NormalizeEvidence(ans.Evidence)
	ans.Gaps = NormalizeGaps(ans.Gaps)
	ans.Complete = len(ans.Gaps) == 0 && !ans.Truncated
}

// GapPresent reports whether a gap code is present.
func GapPresent(gaps []client.DatasetGap, code string) bool {
	for _, g := range gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}

// IntsEqual compares two int slices element-wise.
func IntsEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SortedSet returns the sorted unique non-empty values.
func SortedSet(items []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, s := range items {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// SetDifference returns sorted items present in left but not right.
func SetDifference(left, right []string) []string {
	rightSet := map[string]bool{}
	for _, s := range right {
		rightSet[s] = true
	}
	out := []string{}
	for _, s := range SortedSet(left) {
		if !rightSet[s] {
			out = append(out, s)
		}
	}
	return out
}

// SetIntersection returns sorted items present in both sets.
func SetIntersection(left, right []string) []string {
	rightSet := map[string]bool{}
	for _, s := range right {
		rightSet[s] = true
	}
	out := []string{}
	for _, s := range SortedSet(left) {
		if rightSet[s] {
			out = append(out, s)
		}
	}
	return out
}
