package contextpack

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Claim is a stated value with a trust grade and freshness status. Pack
// claims carry an id, subject, certifier, and evidence binding; claims
// embedded in a subject may omit them.
type Claim struct {
	ID          string   `json:"id,omitempty"`
	Subject     string   `json:"subject,omitempty"`
	Predicate   string   `json:"predicate"`
	Value       any      `json:"value"`
	Grade       string   `json:"grade"`
	Status      string   `json:"status"`
	AsOf        string   `json:"asOf"`
	Source      string   `json:"source"`
	Note        string   `json:"note"`
	CertifiedBy string   `json:"certifiedBy,omitempty"`
	SelfHash    string   `json:"selfHash,omitempty"`
	Binding     *Binding `json:"binding,omitempty"`
}

// Artifact is a named produced file.
type Artifact struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
	Digest string `json:"digest"`
}

// Subject is the record a pack is evaluated against.
type Subject struct {
	ID        string
	Type      string
	Record    any
	Claims    []Claim
	Artifacts []Artifact
	Relations map[string][]map[string]any
}

type subjectFile struct {
	ID        string                      `json:"id"`
	Type      string                      `json:"type"`
	Record    json.RawMessage             `json:"record"`
	Claims    []Claim                     `json:"claims"`
	Artifacts []Artifact                  `json:"artifacts"`
	Relations map[string][]map[string]any `json:"relations"`
}

// LoadSubject reads one strict JSON subject file.
func LoadSubject(path string) (*Subject, error) {
	var sf subjectFile
	if err := decodeFile(path, &sf); err != nil {
		return nil, err
	}
	s := &Subject{
		ID:        sf.ID,
		Type:      sf.Type,
		Claims:    sf.Claims,
		Artifacts: sf.Artifacts,
		Relations: sf.Relations,
	}
	if len(sf.Record) > 0 && string(sf.Record) != "null" {
		if err := json.Unmarshal(sf.Record, &s.Record); err != nil {
			return nil, fmt.Errorf("%s: record: %w", path, err)
		}
	}
	return s, nil
}

// Item is one requirement's outcome.
type Item struct {
	ID       string  `json:"id"`
	Kind     string  `json:"kind"`
	Status   string  `json:"status"`
	Weight   float64 `json:"weight"`
	Grade    string  `json:"grade"`
	AsOf     string  `json:"asOf"`
	Reason   string  `json:"reason"`
	Source   string  `json:"source"`
	Selector string  `json:"selector"`
	Settle   Settle  `json:"settle"`
}

// SourceGap is a named gap for a pack declaration that lacks a source
// reference while the pack requires one.
type SourceGap struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
	Settle Settle `json:"settle"`
}

// Report is the deterministic evaluation result.
type Report struct {
	SchemaVersion string      `json:"schemaVersion"`
	Subject       string      `json:"subject"`
	SubjectType   string      `json:"subjectType"`
	AsOf          string      `json:"asOf"`
	Coverage      float64     `json:"coverage"`
	Answerable    bool        `json:"answerable"`
	Required      int         `json:"required"`
	Satisfied     int         `json:"satisfied"`
	Missing       int         `json:"missing"`
	Unknown       int         `json:"unknown"`
	Stale         int         `json:"stale"`
	Revoked       int         `json:"revoked,omitempty"`
	Invalid       int         `json:"invalid,omitempty"`
	Items         []Item      `json:"items"`
	Next          []Settle    `json:"next"`
	SourceGaps    []SourceGap `json:"sourceGaps,omitempty"`
}

// Evaluate checks the pack's requirements that apply to the subject's type,
// in requirements-file order, and returns a weighted coverage report.
func Evaluate(p *Pack, s *Subject, asOf time.Time) (*Report, error) {
	if p == nil {
		return nil, fmt.Errorf("contextpack: nil pack")
	}
	if s == nil {
		return nil, fmt.Errorf("contextpack: nil subject")
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if s.Type == "" {
		return nil, fmt.Errorf("contextpack: subject type is empty")
	}
	declared := false
	for _, t := range p.SubjectTypes {
		if t == s.Type {
			declared = true
			break
		}
	}
	if !declared {
		return nil, fmt.Errorf("contextpack: subject type %q is not declared by the pack", s.Type)
	}

	report := &Report{
		SchemaVersion: SchemaVersion,
		Subject:       s.ID,
		SubjectType:   s.Type,
		AsOf:          asOf.Format("2006-01-02"),
		Items:         []Item{},
		Next:          []Settle{},
	}
	type pending struct {
		weight float64
		id     string
		settle Settle
	}
	var pendingNext []pending
	var satisfiedWeight, totalWeight float64

	for _, req := range p.Requirements {
		if req.AppliesTo != s.Type {
			continue
		}
		item := evaluateRequirement(p, s, req, asOf)
		report.Items = append(report.Items, item)
		totalWeight += item.Weight
		switch item.Status {
		case StatusSatisfied:
			satisfiedWeight += item.Weight
			report.Satisfied++
		case StatusMissing:
			report.Missing++
		case StatusUnknown:
			report.Unknown++
		case StatusStale:
			report.Stale++
		case StatusRevoked:
			report.Revoked++
		case StatusInvalid:
			report.Invalid++
		}
		if item.Status != StatusSatisfied {
			pendingNext = append(pendingNext, pending{weight: item.Weight, id: item.ID, settle: item.Settle})
		}
	}

	if p.RequireSources {
		for _, t := range p.Terms {
			if strings.TrimSpace(t.Source) != "" {
				continue
			}
			report.SourceGaps = append(report.SourceGaps, SourceGap{
				Kind:   "term",
				ID:     t.ID,
				Reason: fmt.Sprintf("term %q has no source reference", t.ID),
				Settle: Settle{
					Action: fmt.Sprintf("record a source for term %q", t.ID),
					Owner:  t.Owner,
				},
			})
		}
	}

	report.Required = len(report.Items)
	if totalWeight == 0 {
		report.Coverage = 1
	} else {
		report.Coverage = satisfiedWeight / totalWeight
	}
	if p.Thresholds != nil && p.Thresholds.Answerable != nil {
		report.Answerable = report.Coverage >= *p.Thresholds.Answerable
	} else {
		report.Answerable = report.Coverage == 1
	}

	sort.Slice(pendingNext, func(i, j int) bool {
		if pendingNext[i].weight != pendingNext[j].weight {
			return pendingNext[i].weight > pendingNext[j].weight
		}
		return pendingNext[i].id < pendingNext[j].id
	})
	for _, n := range pendingNext {
		report.Next = append(report.Next, n.settle)
	}
	return report, nil
}

func evaluateRequirement(p *Pack, s *Subject, req Requirement, asOf time.Time) Item {
	switch req.Kind {
	case KindFact:
		return evaluateFact(p, s, req, asOf)
	case KindClaim:
		return evaluateClaim(p, s, req, asOf)
	case KindArtifact:
		return evaluateArtifact(s, req)
	case KindRelation:
		return evaluateRelation(p, s, req)
	}
	// Validate rejects unknown kinds, so this is unreachable.
	return Item{ID: req.ID, Kind: req.Kind, Weight: req.Weight, Status: StatusMissing, Reason: "unknown requirement kind", Settle: req.Settle}
}

func evaluateFact(p *Pack, s *Subject, req Requirement, asOf time.Time) Item {
	item := Item{
		ID:       req.ID,
		Kind:     req.Kind,
		Weight:   req.Weight,
		Selector: req.Selector,
		Settle:   req.Settle,
	}
	v, found, err := Resolve(s.Record, req.Selector)
	if err != nil {
		item.Status = StatusMissing
		item.Reason = fmt.Sprintf("selector %q is invalid: %v", req.Selector, err)
		return item
	}
	if !found {
		item.Status = StatusMissing
		item.Reason = fmt.Sprintf("selector %q is missing", req.Selector)
		return item
	}
	est, ok := estimateShape(v)
	if !ok {
		item.Status = StatusUnknown
		item.Reason = fmt.Sprintf("value at selector %q is not an estimate", req.Selector)
		return item
	}

	item.Grade = stringField(est, "evidence")
	item.AsOf = stringField(est, "as_of")
	item.Source = stringField(est, "source")
	note := stringField(est, "note")

	raw, hasValue := est["value"]
	if !hasValue || raw == nil {
		item.Status = StatusUnknown
		item.Reason = note
		if item.Reason == "" {
			if !hasValue {
				item.Reason = "value is missing"
			} else {
				item.Reason = "value is null"
			}
		}
		return item
	}
	if item.Grade == "" {
		item.Status = StatusUnknown
		item.Reason = "evidence grade is missing"
		return item
	}
	if item.Grade == "unknown" {
		item.Status = StatusUnknown
		item.Reason = note
		if item.Reason == "" {
			item.Reason = `evidence is "unknown"`
		}
		return item
	}
	if p.RequireSources && strings.TrimSpace(item.Source) == "" {
		item.Status = StatusMissing
		item.Reason = "source reference is required"
		return item
	}

	if req.MinGrade != "" {
		got, declared := p.gradeRank(item.Grade)
		need, _ := p.gradeRank(req.MinGrade)
		if !declared {
			item.Status = StatusMissing
			item.Reason = fmt.Sprintf("grade %q is not declared", item.Grade)
			return item
		}
		if got < need {
			item.Status = StatusMissing
			item.Reason = fmt.Sprintf("grade %q is below required %q", item.Grade, req.MinGrade)
			return item
		}
	}

	if req.MaxAgeDays > 0 {
		if item.AsOf == "" {
			item.Status = StatusStale
			item.Reason = "as_of is missing"
			return item
		}
		age, valid := ageDays(asOf, item.AsOf)
		if !valid {
			item.Status = StatusStale
			item.Reason = fmt.Sprintf("as_of %q is not a valid date", item.AsOf)
			return item
		}
		if age < 0 {
			item.Status = StatusStale
			item.Reason = fmt.Sprintf("as_of %q is in the future", item.AsOf)
			return item
		}
		if age > req.MaxAgeDays {
			item.Status = StatusStale
			item.Reason = fmt.Sprintf("as_of %q is older than %d days", item.AsOf, req.MaxAgeDays)
			return item
		}
	}

	item.Status = StatusSatisfied
	return item
}

func evaluateClaim(p *Pack, s *Subject, req Requirement, asOf time.Time) Item {
	item := Item{
		ID:     req.ID,
		Kind:   req.Kind,
		Weight: req.Weight,
		Settle: req.Settle,
	}
	var claim *Claim
	fromPack := false
	if packClaim, ok := p.findClaimFor(s.ID, req.Predicate); ok {
		claim = packClaim
		fromPack = true
	} else {
		for i := range s.Claims {
			if s.Claims[i].Predicate == req.Predicate {
				claim = &s.Claims[i]
				break
			}
		}
	}
	if claim == nil {
		item.Status = StatusMissing
		item.Reason = fmt.Sprintf("no claim for predicate %q", req.Predicate)
		return item
	}
	item.Grade = claim.Grade
	item.AsOf = claim.AsOf
	item.Source = claim.Source
	if fromPack {
		status := p.ClaimStatus(*claim)
		switch status.State {
		case StatusRevoked:
			item.Status = StatusRevoked
			item.Reason = claimStatusReason(status, fmt.Sprintf("claim %q is revoked", req.Predicate))
			return item
		case StatusStale:
			item.Status = StatusStale
			item.Reason = claimStatusReason(status, fmt.Sprintf("claim %q is stale", req.Predicate))
			return item
		}
	}
	if claim.Status == "stale" {
		item.Status = StatusStale
		item.Reason = fmt.Sprintf("claim %q is stale", req.Predicate)
		return item
	}
	if claim.Value == nil {
		item.Status = StatusUnknown
		item.Reason = claim.Note
		if item.Reason == "" {
			item.Reason = "claim value is null"
		}
		return item
	}
	if claim.Grade == "" {
		item.Status = StatusUnknown
		item.Reason = "claim grade is missing"
		return item
	}
	if p.RequireSources && strings.TrimSpace(item.Source) == "" {
		item.Status = StatusMissing
		item.Reason = "source reference is required"
		return item
	}
	if req.MinGrade != "" {
		got, declared := p.gradeRank(claim.Grade)
		need, _ := p.gradeRank(req.MinGrade)
		if !declared {
			item.Status = StatusMissing
			item.Reason = fmt.Sprintf("claim grade %q is not declared", claim.Grade)
			return item
		}
		if got < need {
			item.Status = StatusMissing
			item.Reason = fmt.Sprintf("claim grade %q is below required %q", claim.Grade, req.MinGrade)
			return item
		}
	}
	if req.MaxAgeDays > 0 {
		if item.AsOf == "" {
			item.Status = StatusStale
			item.Reason = "as_of is missing"
			return item
		}
		age, valid := ageDays(asOf, item.AsOf)
		if !valid {
			item.Status = StatusStale
			item.Reason = fmt.Sprintf("as_of %q is not a valid date", item.AsOf)
			return item
		}
		if age < 0 {
			item.Status = StatusStale
			item.Reason = fmt.Sprintf("as_of %q is in the future", item.AsOf)
			return item
		}
		if age > req.MaxAgeDays {
			item.Status = StatusStale
			item.Reason = fmt.Sprintf("as_of %q is older than %d days", item.AsOf, req.MaxAgeDays)
			return item
		}
	}
	item.Status = StatusSatisfied
	return item
}

// claimStatusReason joins the verification reasons into one item reason.
func claimStatusReason(status ClaimStatus, fallback string) string {
	if len(status.Reasons) == 0 {
		return fallback
	}
	return strings.Join(status.Reasons, "; ")
}

func evaluateArtifact(s *Subject, req Requirement) Item {
	item := Item{
		ID:     req.ID,
		Kind:   req.Kind,
		Weight: req.Weight,
		Settle: req.Settle,
	}
	var artifact *Artifact
	for i := range s.Artifacts {
		if s.Artifacts[i].Name == req.Artifact {
			artifact = &s.Artifacts[i]
			break
		}
	}
	if artifact == nil {
		item.Status = StatusMissing
		item.Reason = fmt.Sprintf("no artifact named %q", req.Artifact)
		return item
	}
	item.Source = artifact.Commit
	if req.Digest && artifact.Digest == "" {
		item.Status = StatusMissing
		item.Reason = fmt.Sprintf("artifact %q has no digest", req.Artifact)
		return item
	}
	item.Status = StatusSatisfied
	return item
}

func evaluateRelation(p *Pack, s *Subject, req Requirement) Item {
	item := Item{
		ID:     req.ID,
		Kind:   req.Kind,
		Weight: req.Weight,
		Settle: req.Settle,
	}
	min := req.MinCount
	if min <= 0 {
		min = 1
	}
	entries := s.Relations[req.Predicate]
	count := len(entries)
	if count < min {
		item.Status = StatusMissing
		item.Reason = fmt.Sprintf("relation %q has %d entries; need at least %d", req.Predicate, count, min)
		return item
	}
	if decl, ok := p.relationDeclFor(s.Type, req.Predicate); ok {
		if violations := relationViolations(p, s, decl, entries); len(violations) > 0 {
			item.Status = StatusInvalid
			item.Reason = violations[0].message
			return item
		}
	}
	item.Status = StatusSatisfied
	return item
}

// estimateShape recognizes the declared estimate object. Objects without any
// estimate key are treated as non-estimate leaves.
func estimateShape(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	for _, k := range []string{"value", "unit", "evidence", "source", "as_of", "note"} {
		if _, ok := m[k]; ok {
			return m, true
		}
	}
	return nil, false
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func ageDays(asOf time.Time, date string) (int, bool) {
	t, ok := parseDate(date)
	if !ok {
		return 0, false
	}
	start := dateOnly(t)
	end := dateOnly(asOf)
	return int(end.Sub(start).Hours() / 24), true
}

func parseDate(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02", time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
