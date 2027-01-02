package contextpack

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

// Change kinds reported by Diff.
const (
	ChangeAdded   = "added"
	ChangeRemoved = "removed"
	ChangeChanged = "changed"
)

// RequirementChange names one requirement that differs between two packs.
type RequirementChange struct {
	ID     string `json:"id"`
	Change string `json:"change"`
}

// RelationChange names one relation declaration that differs between packs.
type RelationChange struct {
	From      string `json:"from"`
	Predicate string `json:"predicate"`
	To        string `json:"to"`
	Change    string `json:"change"`
}

// TermChange names one term that differs between two packs.
type TermChange struct {
	ID     string `json:"id"`
	Change string `json:"change"`
}

// StatusChange is one requirement's status transition for a subject.
type StatusChange struct {
	Requirement string `json:"requirement"`
	From        string `json:"from"`
	To          string `json:"to"`
	Reason      string `json:"reason,omitempty"`
}

// SubjectImpact reports how one subject's coverage changes between packs.
// Added/Removed mark subject records present in only one pack.
type SubjectImpact struct {
	Subject       string         `json:"subject"`
	SubjectType   string         `json:"subjectType,omitempty"`
	OldType       string         `json:"oldType,omitempty"`
	NewType       string         `json:"newType,omitempty"`
	Added         bool           `json:"added,omitempty"`
	Removed       bool           `json:"removed,omitempty"`
	OldCoverage   *float64       `json:"oldCoverage,omitempty"`
	NewCoverage   *float64       `json:"newCoverage,omitempty"`
	OldAnswerable *bool          `json:"oldAnswerable,omitempty"`
	NewAnswerable *bool          `json:"newAnswerable,omitempty"`
	Changes       []StatusChange `json:"changes"`
	Error         string         `json:"error,omitempty"`
}

// ClaimImpact reports a claim added or removed between packs, or whose
// verification state or reasons changed.
type ClaimImpact struct {
	ID        string   `json:"id"`
	Subject   string   `json:"subject,omitempty"`
	Predicate string   `json:"predicate,omitempty"`
	Change    string   `json:"change"`
	OldState  string   `json:"oldState,omitempty"`
	NewState  string   `json:"newState,omitempty"`
	Reasons   []string `json:"reasons"`
}

// DiffReport is the deterministic, offline impact of moving from one pack
// revision to another, computed with the same evaluator as coverage.
type DiffReport struct {
	SchemaVersion string              `json:"schemaVersion"`
	Pack          string              `json:"pack,omitempty"`
	Against       string              `json:"against,omitempty"`
	AsOf          string              `json:"asOf"`
	Impacted      bool                `json:"impacted"`
	Requirements  []RequirementChange `json:"requirements"`
	Relations     []RelationChange    `json:"relations"`
	Terms         []TermChange        `json:"terms"`
	Subjects      []SubjectImpact     `json:"subjects"`
	Claims        []ClaimImpact       `json:"claims"`
}

// Diff compares oldPack (the baseline revision) to newPack (the current
// revision) at asOf: requirement/relation/term declarations that changed,
// subjects whose coverage or per-requirement status changed, and claims that
// were added (when non-current), removed, or whose verification state or
// reasons changed. A claim that is stale or revoked in both packs with the
// same reasons is unchanged and not reported. Results are sorted
// deterministically and never touch the network.
func Diff(oldPack, newPack *Pack, asOf time.Time) (*DiffReport, error) {
	if oldPack == nil {
		return nil, fmt.Errorf("contextpack: nil baseline pack")
	}
	if newPack == nil {
		return nil, fmt.Errorf("contextpack: nil current pack")
	}
	if err := oldPack.Validate(); err != nil {
		return nil, fmt.Errorf("baseline pack: %w", err)
	}
	if err := newPack.Validate(); err != nil {
		return nil, fmt.Errorf("current pack: %w", err)
	}

	report := &DiffReport{
		SchemaVersion: SchemaVersion,
		AsOf:          asOf.Format("2006-01-02"),
		Requirements:  []RequirementChange{},
		Relations:     []RelationChange{},
		Terms:         []TermChange{},
		Subjects:      []SubjectImpact{},
		Claims:        []ClaimImpact{},
	}
	report.Requirements = diffRequirements(oldPack.Requirements, newPack.Requirements)
	report.Relations = diffRelations(oldPack.Relations, newPack.Relations)
	report.Terms = diffTerms(oldPack.Terms, newPack.Terms)

	oldSubjects, err := subjectsByID(oldPack)
	if err != nil {
		return nil, fmt.Errorf("baseline subjects: %w", err)
	}
	newSubjects, err := subjectsByID(newPack)
	if err != nil {
		return nil, fmt.Errorf("current subjects: %w", err)
	}
	subjectIDs := unionKeys(oldSubjects, newSubjects)
	for _, id := range subjectIDs {
		oldS, hasOld := oldSubjects[id]
		newS, hasNew := newSubjects[id]
		impact := diffSubject(oldPack, newPack, id, oldS, newS, hasOld, hasNew, asOf)
		if impact != nil {
			report.Subjects = append(report.Subjects, *impact)
		}
	}
	report.Claims = diffClaims(oldPack, newPack)
	report.Impacted = len(report.Requirements) > 0 || len(report.Relations) > 0 ||
		len(report.Terms) > 0 || len(report.Subjects) > 0 || len(report.Claims) > 0
	return report, nil
}

func diffRequirements(oldReqs, newReqs []Requirement) []RequirementChange {
	oldByID := make(map[string]Requirement, len(oldReqs))
	newByID := make(map[string]Requirement, len(newReqs))
	for _, r := range oldReqs {
		oldByID[r.ID] = r
	}
	for _, r := range newReqs {
		newByID[r.ID] = r
	}
	ids := unionKeys(oldByID, newByID)
	out := []RequirementChange{}
	for _, id := range ids {
		o, hasOld := oldByID[id]
		n, hasNew := newByID[id]
		change := ""
		switch {
		case !hasOld:
			change = ChangeAdded
		case !hasNew:
			change = ChangeRemoved
		case !reflect.DeepEqual(o, n):
			change = ChangeChanged
		}
		if change != "" {
			out = append(out, RequirementChange{ID: id, Change: change})
		}
	}
	return out
}

type relationKey struct {
	from      string
	predicate string
	to        string
}

func (k relationKey) less(other relationKey) bool {
	if k.from != other.from {
		return k.from < other.from
	}
	if k.predicate != other.predicate {
		return k.predicate < other.predicate
	}
	return k.to < other.to
}

func diffRelations(oldRels, newRels []RelationDecl) []RelationChange {
	oldByKey := make(map[relationKey]RelationDecl, len(oldRels))
	newByKey := make(map[relationKey]RelationDecl, len(newRels))
	for _, r := range oldRels {
		oldByKey[relationKey{r.From, r.Predicate, r.To}] = r
	}
	for _, r := range newRels {
		newByKey[relationKey{r.From, r.Predicate, r.To}] = r
	}
	keys := make([]relationKey, 0, len(oldByKey)+len(newByKey))
	seen := map[relationKey]bool{}
	for k := range oldByKey {
		seen[k] = true
		keys = append(keys, k)
	}
	for k := range newByKey {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].less(keys[j]) })
	out := []RelationChange{}
	for _, k := range keys {
		o, hasOld := oldByKey[k]
		n, hasNew := newByKey[k]
		change := ""
		switch {
		case !hasOld:
			change = ChangeAdded
		case !hasNew:
			change = ChangeRemoved
		case !reflect.DeepEqual(o, n):
			change = ChangeChanged
		}
		if change != "" {
			out = append(out, RelationChange{From: k.from, Predicate: k.predicate, To: k.to, Change: change})
		}
	}
	return out
}

func diffTerms(oldTerms, newTerms []Term) []TermChange {
	oldByID := make(map[string]Term, len(oldTerms))
	newByID := make(map[string]Term, len(newTerms))
	for _, t := range oldTerms {
		oldByID[t.ID] = t
	}
	for _, t := range newTerms {
		newByID[t.ID] = t
	}
	ids := unionKeys(oldByID, newByID)
	out := []TermChange{}
	for _, id := range ids {
		o, hasOld := oldByID[id]
		n, hasNew := newByID[id]
		change := ""
		switch {
		case !hasOld:
			change = ChangeAdded
		case !hasNew:
			change = ChangeRemoved
		case !reflect.DeepEqual(o, n):
			change = ChangeChanged
		}
		if change != "" {
			out = append(out, TermChange{ID: id, Change: change})
		}
	}
	return out
}

func subjectsByID(p *Pack) (map[string]*Subject, error) {
	out := map[string]*Subject{}
	if p == nil || p.Dir == "" {
		return out, nil
	}
	dir := filepath.Join(p.Dir, "subjects")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		s, err := LoadSubject(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if s.ID == "" {
			s.ID = strings.TrimSuffix(name, ".json")
		}
		out[s.ID] = s
	}
	return out, nil
}

func unionKeys[V any](a, b map[string]V) []string {
	seen := make(map[string]bool, len(a)+len(b))
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		seen[k] = true
		keys = append(keys, k)
	}
	for k := range b {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func diffSubject(oldPack, newPack *Pack, id string, oldS, newS *Subject, hasOld, hasNew bool, asOf time.Time) *SubjectImpact {
	impact := &SubjectImpact{
		Subject: id,
		Changes: []StatusChange{},
	}
	if hasNew {
		impact.SubjectType = newS.Type
	} else if hasOld {
		impact.SubjectType = oldS.Type
	}
	if hasOld && hasNew && oldS.Type != newS.Type {
		impact.OldType = oldS.Type
		impact.NewType = newS.Type
	}
	if !hasOld {
		impact.Added = true
	}
	if !hasNew {
		impact.Removed = true
	}

	var oldReport, newReport *Report
	var errs []string
	if hasOld {
		rep, err := Evaluate(oldPack, oldS, asOf)
		if err != nil {
			errs = append(errs, fmt.Sprintf("baseline: %v", err))
		} else {
			oldReport = rep
			c := rep.Coverage
			a := rep.Answerable
			impact.OldCoverage = &c
			impact.OldAnswerable = &a
		}
	}
	if hasNew {
		rep, err := Evaluate(newPack, newS, asOf)
		if err != nil {
			errs = append(errs, fmt.Sprintf("current: %v", err))
		} else {
			newReport = rep
			c := rep.Coverage
			a := rep.Answerable
			impact.NewCoverage = &c
			impact.NewAnswerable = &a
		}
	}
	if len(errs) > 0 {
		impact.Error = strings.Join(errs, "; ")
	}

	if oldReport != nil && newReport != nil {
		oldItems := make(map[string]Item, len(oldReport.Items))
		newItems := make(map[string]Item, len(newReport.Items))
		ids := make([]string, 0, len(oldReport.Items)+len(newReport.Items))
		seen := map[string]bool{}
		for _, it := range oldReport.Items {
			oldItems[it.ID] = it
			if !seen[it.ID] {
				seen[it.ID] = true
				ids = append(ids, it.ID)
			}
		}
		for _, it := range newReport.Items {
			newItems[it.ID] = it
			if !seen[it.ID] {
				seen[it.ID] = true
				ids = append(ids, it.ID)
			}
		}
		sort.Strings(ids)
		for _, rid := range ids {
			oi, ook := oldItems[rid]
			ni, nok := newItems[rid]
			from, to := "", ""
			if ook {
				from = oi.Status
			}
			if nok {
				to = ni.Status
			}
			if from == to {
				continue
			}
			ch := StatusChange{Requirement: rid, From: from, To: to}
			if nok && to != StatusSatisfied {
				ch.Reason = ni.Reason
			}
			impact.Changes = append(impact.Changes, ch)
		}
	}

	changed := impact.Added || impact.Removed || impact.Error != "" ||
		len(impact.Changes) > 0 || impact.OldType != "" ||
		!equalFloatPointers(impact.OldCoverage, impact.NewCoverage) ||
		!equalBoolPointers(impact.OldAnswerable, impact.NewAnswerable)
	if !changed {
		return nil
	}
	return impact
}

func equalFloatPointers(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalBoolPointers(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func diffClaims(oldPack, newPack *Pack) []ClaimImpact {
	oldByID := make(map[string]Claim, len(oldPack.Claims))
	newByID := make(map[string]Claim, len(newPack.Claims))
	for _, c := range oldPack.Claims {
		oldByID[c.ID] = c
	}
	for _, c := range newPack.Claims {
		newByID[c.ID] = c
	}
	ids := unionKeys(oldByID, newByID)
	out := []ClaimImpact{}
	for _, id := range ids {
		oldC, hasOld := oldByID[id]
		newC, hasNew := newByID[id]
		switch {
		case hasOld && !hasNew:
			st := oldPack.ClaimStatus(oldC)
			out = append(out, ClaimImpact{
				ID:        id,
				Subject:   oldC.Subject,
				Predicate: oldC.Predicate,
				Change:    ChangeRemoved,
				OldState:  st.State,
				Reasons:   append([]string{}, st.Reasons...),
			})
		case !hasOld && hasNew:
			st := newPack.ClaimStatus(newC)
			if st.State != EvidenceCurrent {
				out = append(out, ClaimImpact{
					ID:        id,
					Subject:   newC.Subject,
					Predicate: newC.Predicate,
					Change:    ChangeAdded,
					NewState:  st.State,
					Reasons:   append([]string{}, st.Reasons...),
				})
			}
		case hasOld && hasNew:
			oldSt := oldPack.ClaimStatus(oldC)
			newSt := newPack.ClaimStatus(newC)
			if oldSt.State != newSt.State ||
				!reflect.DeepEqual(oldSt.Reasons, newSt.Reasons) {
				out = append(out, ClaimImpact{
					ID:        id,
					Subject:   newC.Subject,
					Predicate: newC.Predicate,
					Change:    ChangeChanged,
					OldState:  oldSt.State,
					NewState:  newSt.State,
					Reasons:   append([]string{}, newSt.Reasons...),
				})
			}
		}
	}
	return out
}
