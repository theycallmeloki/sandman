package contextpack

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Knowledge record subject types returned by task-scoped resolve.
const (
	SubjectTypeDecision   = "decision"
	SubjectTypeFix        = "fix"
	SubjectTypeConvention = "convention"
)

// Resolve defaults and bounds.
const (
	DefaultResolveLimit = 20
	maxResolveDepth     = 2
)

// ResolveInput selects the seeds for a task-scoped resolve. Query is matched
// by keywords; Subjects are named subject ids that seed traversal directly.
// At least one of Query and Subjects must be set.
type ResolveInput struct {
	Query    string
	Subjects []string
	AsOf     time.Time
	Limit    int
}

// ResolvedClaim is one claim attached to a resolved record, with its verified
// state and source reference.
type ResolvedClaim struct {
	ID        string   `json:"id,omitempty"`
	Predicate string   `json:"predicate"`
	Value     any      `json:"value"`
	Grade     string   `json:"grade"`
	AsOf      string   `json:"asOf,omitempty"`
	Source    string   `json:"source"`
	State     string   `json:"state"`
	Reasons   []string `json:"reasons,omitempty"`
}

// ResolvedRecord is one decision, fix, or convention linked to the task.
type ResolvedRecord struct {
	ID        string              `json:"id"`
	Type      string              `json:"type"`
	Title     string              `json:"title,omitempty"`
	Summary   string              `json:"summary,omitempty"`
	Match     string              `json:"match"`
	Score     int                 `json:"score"`
	Relations map[string][]string `json:"relations,omitempty"`
	Claims    []ResolvedClaim     `json:"claims"`
	Sources   []string            `json:"sources"`
}

// ResolveGap is one named gap in a resolution. Kinds are "missing_source",
// "coverage", and "no_match".
type ResolveGap struct {
	Kind    string  `json:"kind"`
	Subject string  `json:"subject,omitempty"`
	ID      string  `json:"id,omitempty"`
	Status  string  `json:"status,omitempty"`
	Reason  string  `json:"reason"`
	Settle  *Settle `json:"settle,omitempty"`
}

// Resolution is the deterministic result of ResolveTask.
type Resolution struct {
	SchemaVersion string           `json:"schemaVersion"`
	Query         string           `json:"query,omitempty"`
	AsOf          string           `json:"asOf"`
	Matched       []string         `json:"matched"`
	Decisions     []ResolvedRecord `json:"decisions"`
	Fixes         []ResolvedRecord `json:"fixes"`
	Conventions   []ResolvedRecord `json:"conventions"`
	Gaps          []ResolveGap     `json:"gaps"`
	Truncated     bool             `json:"truncated,omitempty"`
}

type resolveSeed struct {
	id    string
	match string
	score int
}

type resolveReach struct {
	match string
	score int
}

// ResolveTask resolves task-scoped context from a pack: keyword matches and
// named subject seeds, relation traversal up to two hops, and the decisions,
// fixes, conventions, source references, and named gaps reachable from them.
// It is deterministic, offline, and never uses embeddings or a model.
func ResolveTask(p *Pack, in ResolveInput) (*Resolution, error) {
	if p == nil {
		return nil, fmt.Errorf("contextpack: nil pack")
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	query := strings.TrimSpace(in.Query)
	if query == "" && len(in.Subjects) == 0 {
		return nil, fmt.Errorf("contextpack: query or subject is required")
	}
	subjects, err := p.LoadSubjects()
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*Subject, len(subjects))
	for _, s := range subjects {
		byID[s.ID] = s
	}
	for _, id := range in.Subjects {
		if _, ok := byID[id]; !ok {
			return nil, fmt.Errorf("contextpack: subject %q not found in pack", id)
		}
	}
	asOf := in.AsOf
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultResolveLimit
	}

	qTokens := resolveQueryTokens(query)
	scores := make(map[string]int, len(subjects))
	for _, s := range subjects {
		set := subjectTokenSet(s)
		score := 0
		for _, tok := range qTokens {
			if set[tok] {
				score++
			}
		}
		scores[s.ID] = score
	}

	named := make(map[string]bool, len(in.Subjects))
	seeds := make([]resolveSeed, 0, len(in.Subjects))
	for _, id := range in.Subjects {
		if named[id] {
			continue
		}
		named[id] = true
		seeds = append(seeds, resolveSeed{id: id, match: "subject", score: scores[id]})
	}
	keywordIDs := make([]string, 0, len(subjects))
	for _, s := range subjects {
		if named[s.ID] || scores[s.ID] == 0 {
			continue
		}
		keywordIDs = append(keywordIDs, s.ID)
	}
	sort.Slice(keywordIDs, func(i, j int) bool {
		if scores[keywordIDs[i]] != scores[keywordIDs[j]] {
			return scores[keywordIDs[i]] > scores[keywordIDs[j]]
		}
		return keywordIDs[i] < keywordIDs[j]
	})
	if len(keywordIDs) > limit {
		keywordIDs = keywordIDs[:limit]
	}
	for _, id := range keywordIDs {
		seeds = append(seeds, resolveSeed{id: id, match: "keyword", score: scores[id]})
	}

	res := &Resolution{
		SchemaVersion: SchemaVersion,
		Query:         query,
		AsOf:          asOf.Format("2006-01-02"),
		Matched:       make([]string, 0, len(seeds)),
		Decisions:     []ResolvedRecord{},
		Fixes:         []ResolvedRecord{},
		Conventions:   []ResolvedRecord{},
		Gaps:          []ResolveGap{},
	}
	for _, seed := range seeds {
		res.Matched = append(res.Matched, seed.id)
	}
	if len(seeds) == 0 {
		res.Gaps = append(res.Gaps, ResolveGap{
			Kind:   "no_match",
			ID:     "resolve",
			Reason: fmt.Sprintf("no subjects matched query %q", query),
		})
		return res, nil
	}

	adj := relationAdjacency(subjects)
	reached := make(map[string]resolveReach, len(subjects))
	depth := make(map[string]int, len(subjects))
	queue := make([]string, 0, len(subjects))
	for _, seed := range seeds {
		reached[seed.id] = resolveReach{match: seed.match, score: seed.score}
		depth[seed.id] = 0
		queue = append(queue, seed.id)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		d := depth[cur]
		if d >= maxResolveDepth {
			continue
		}
		for _, nb := range adj[cur] {
			if _, ok := reached[nb]; ok {
				continue
			}
			reached[nb] = resolveReach{match: "relation", score: scores[nb]}
			depth[nb] = d + 1
			queue = append(queue, nb)
		}
	}

	var decisions, fixes, conventions []ResolvedRecord
	for _, s := range subjects {
		reach, ok := reached[s.ID]
		if !ok {
			continue
		}
		switch s.Type {
		case SubjectTypeDecision:
			decisions = append(decisions, resolvedRecord(p, s, reach))
		case SubjectTypeFix:
			fixes = append(fixes, resolvedRecord(p, s, reach))
		case SubjectTypeConvention:
			conventions = append(conventions, resolvedRecord(p, s, reach))
		}
	}
	sortResolvedRecords(decisions)
	sortResolvedRecords(fixes)
	sortResolvedRecords(conventions)

	remaining := limit
	truncate := func(records []ResolvedRecord) []ResolvedRecord {
		if len(records) <= remaining {
			remaining -= len(records)
			return records
		}
		kept := records[:remaining]
		remaining = 0
		res.Truncated = true
		return kept
	}
	res.Decisions = truncate(decisions)
	res.Fixes = truncate(fixes)
	res.Conventions = truncate(conventions)

	for _, records := range [][]ResolvedRecord{res.Decisions, res.Fixes, res.Conventions} {
		for _, record := range records {
			for _, claim := range record.Claims {
				if strings.TrimSpace(claim.Source) != "" {
					continue
				}
				settle := Settle{Action: fmt.Sprintf("record a source for %s %s", record.ID, claim.Predicate)}
				res.Gaps = append(res.Gaps, ResolveGap{
					Kind:    "missing_source",
					Subject: record.ID,
					ID:      claim.Predicate,
					Reason:  fmt.Sprintf("%s %q has no source reference", record.Type, claim.Predicate),
					Settle:  &settle,
				})
			}
		}
	}
	if p.RequireSources {
		for _, t := range p.Terms {
			if strings.TrimSpace(t.Source) != "" {
				continue
			}
			settle := Settle{Action: fmt.Sprintf("record a source for term %q", t.ID), Owner: t.Owner}
			res.Gaps = append(res.Gaps, ResolveGap{
				Kind:    "missing_source",
				Subject: "term",
				ID:      t.ID,
				Reason:  fmt.Sprintf("term %q has no source reference", t.ID),
				Settle:  &settle,
			})
		}
	}

	reachedIDs := make([]string, 0, len(reached))
	for id := range reached {
		reachedIDs = append(reachedIDs, id)
	}
	sort.Strings(reachedIDs)
	for _, id := range reachedIDs {
		s := byID[id]
		report, err := Evaluate(p, s, asOf)
		if err != nil {
			return nil, err
		}
		for _, item := range report.Items {
			if item.Status == StatusSatisfied {
				continue
			}
			var settle *Settle
			if item.Settle.Action != "" || item.Settle.Owner != "" || item.Settle.Effort != "" {
				sv := item.Settle
				settle = &sv
			}
			res.Gaps = append(res.Gaps, ResolveGap{
				Kind:    "coverage",
				Subject: s.ID,
				ID:      item.ID,
				Status:  item.Status,
				Reason:  item.Reason,
				Settle:  settle,
			})
		}
	}
	return res, nil
}

func resolvedRecord(p *Pack, s *Subject, reach resolveReach) ResolvedRecord {
	record := ResolvedRecord{
		ID:      s.ID,
		Type:    s.Type,
		Title:   recordString(s, "title"),
		Summary: recordString(s, "summary"),
		Match:   reach.match,
		Score:   reach.score,
		Claims:  resolvedClaims(p, s),
		Sources: []string{},
	}
	if record.Title == "" {
		record.Title = s.ID
	}
	if len(s.Relations) > 0 {
		record.Relations = make(map[string][]string, len(s.Relations))
		preds := make([]string, 0, len(s.Relations))
		for pred := range s.Relations {
			preds = append(preds, pred)
		}
		sort.Strings(preds)
		for _, pred := range preds {
			seen := make(map[string]bool, len(s.Relations[pred]))
			targets := make([]string, 0, len(s.Relations[pred]))
			for _, entry := range s.Relations[pred] {
				id, ok := entry["id"].(string)
				if !ok || id == "" || seen[id] {
					continue
				}
				seen[id] = true
				targets = append(targets, id)
			}
			if len(targets) == 0 {
				continue
			}
			sort.Strings(targets)
			record.Relations[pred] = targets
		}
		if len(record.Relations) == 0 {
			record.Relations = nil
		}
	}
	sourceSet := make(map[string]bool, len(record.Claims))
	for _, c := range record.Claims {
		if strings.TrimSpace(c.Source) != "" {
			sourceSet[c.Source] = true
		}
	}
	for source := range sourceSet {
		record.Sources = append(record.Sources, source)
	}
	sort.Strings(record.Sources)
	return record
}

func resolvedClaims(p *Pack, s *Subject) []ResolvedClaim {
	out := make([]ResolvedClaim, 0, len(s.Claims))
	seenPredicates := make(map[string]bool)
	packClaims := make([]Claim, 0)
	for _, c := range p.Claims {
		if c.Subject == s.ID {
			packClaims = append(packClaims, c)
		}
	}
	sort.Slice(packClaims, func(i, j int) bool {
		if packClaims[i].Predicate != packClaims[j].Predicate {
			return packClaims[i].Predicate < packClaims[j].Predicate
		}
		return packClaims[i].ID < packClaims[j].ID
	})
	for _, c := range packClaims {
		status := p.ClaimStatus(c)
		out = append(out, ResolvedClaim{
			ID:        c.ID,
			Predicate: c.Predicate,
			Value:     c.Value,
			Grade:     c.Grade,
			AsOf:      c.AsOf,
			Source:    c.Source,
			State:     status.State,
			Reasons:   status.Reasons,
		})
		seenPredicates[c.Predicate] = true
	}
	embedded := make([]Claim, 0)
	for _, c := range s.Claims {
		if seenPredicates[c.Predicate] {
			continue
		}
		embedded = append(embedded, c)
	}
	sort.SliceStable(embedded, func(i, j int) bool {
		return embedded[i].Predicate < embedded[j].Predicate
	})
	for _, c := range embedded {
		state := c.Status
		var reasons []string
		switch state {
		case "":
			state = EvidenceCurrent
		case StatusStale, StatusRevoked:
			reasons = append(reasons, fmt.Sprintf("stored status is %s", state))
		}
		out = append(out, ResolvedClaim{
			ID:        c.ID,
			Predicate: c.Predicate,
			Value:     c.Value,
			Grade:     c.Grade,
			AsOf:      c.AsOf,
			Source:    c.Source,
			State:     state,
			Reasons:   reasons,
		})
	}
	return out
}

func sortResolvedRecords(records []ResolvedRecord) {
	rank := func(match string) int {
		switch match {
		case "subject":
			return 0
		case "keyword":
			return 1
		default:
			return 2
		}
	}
	sort.Slice(records, func(i, j int) bool {
		ri, rj := rank(records[i].Match), rank(records[j].Match)
		if ri != rj {
			return ri < rj
		}
		if records[i].Score != records[j].Score {
			return records[i].Score > records[j].Score
		}
		return records[i].ID < records[j].ID
	})
}

func recordString(s *Subject, key string) string {
	m, ok := s.Record.(map[string]any)
	if !ok {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func subjectTokenSet(s *Subject) map[string]bool {
	set := make(map[string]bool)
	add := func(text string) {
		for _, tok := range splitTokens(text) {
			set[tok] = true
		}
	}
	add(s.ID)
	add(s.Type)
	addRecordStrings(s.Record, add)
	for _, c := range s.Claims {
		add(c.Predicate)
		addRecordStrings(c.Value, add)
	}
	for _, entries := range s.Relations {
		for _, entry := range entries {
			if id, ok := entry["id"].(string); ok {
				add(id)
			}
		}
	}
	return set
}

func addRecordStrings(v any, add func(string)) {
	switch x := v.(type) {
	case string:
		add(x)
	case []string:
		for _, s := range x {
			add(s)
		}
	case []any:
		for _, e := range x {
			addRecordStrings(e, add)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			addRecordStrings(x[k], add)
		}
	}
}

var resolveStopwords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "before": true, "by": true, "do": true, "does": true,
	"for": true, "from": true, "how": true, "in": true, "into": true,
	"is": true, "it": true, "not": true, "of": true, "on": true, "or": true,
	"should": true, "that": true, "the": true, "this": true, "to": true,
	"use": true, "when": true, "with": true, "without": true,
}

func resolveQueryTokens(query string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, tok := range splitTokens(query) {
		if len(tok) < 2 || resolveStopwords[tok] || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

func splitTokens(s string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		out = append(out, strings.ToLower(b.String()))
		b.Reset()
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
	return out
}

// relationAdjacency builds an undirected neighbor index over subject
// relations whose entries name another loaded subject id. Each neighbor list
// is sorted so traversal order is deterministic.
func relationAdjacency(subjects []*Subject) map[string][]string {
	known := make(map[string]bool, len(subjects))
	sets := make(map[string]map[string]bool, len(subjects))
	for _, s := range subjects {
		known[s.ID] = true
		sets[s.ID] = make(map[string]bool)
	}
	for _, s := range subjects {
		preds := make([]string, 0, len(s.Relations))
		for pred := range s.Relations {
			preds = append(preds, pred)
		}
		sort.Strings(preds)
		for _, pred := range preds {
			for _, entry := range s.Relations[pred] {
				id, ok := entry["id"].(string)
				if !ok || id == "" || id == s.ID || !known[id] {
					continue
				}
				sets[s.ID][id] = true
				sets[id][s.ID] = true
			}
		}
	}
	adj := make(map[string][]string, len(sets))
	for id, set := range sets {
		list := make([]string, 0, len(set))
		for nb := range set {
			list = append(list, nb)
		}
		sort.Strings(list)
		adj[id] = list
	}
	return adj
}
