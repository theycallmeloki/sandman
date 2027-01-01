package contextpack

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// RelationViolation codes reported by relation constraint checks.
const (
	CodeRelationCardinality = "relation_cardinality"
	CodeRelationTargetType  = "relation_target_type"
	CodeRelationInverse     = "relation_inverse"
)

// Diagnostic is one deterministic context-pack validation finding. Path is
// relative to the pack directory (for example "subjects/demo.json").
type Diagnostic struct {
	Code      string `json:"code"`
	Path      string `json:"path"`
	Subject   string `json:"subject,omitempty"`
	Predicate string `json:"predicate,omitempty"`
	Message   string `json:"message"`
}

// relationViolation is an internal constraint failure for one predicate.
type relationViolation struct {
	code      string
	predicate string
	message   string
}

// relationDeclFor returns the declaration matching a subject type and
// predicate, in relations-file order.
func (p *Pack) relationDeclFor(subjectType, predicate string) (*RelationDecl, bool) {
	if p == nil {
		return nil, false
	}
	for i := range p.Relations {
		r := &p.Relations[i]
		if r.From == subjectType && r.Predicate == predicate {
			return r, true
		}
	}
	return nil, false
}

// loadSubjectIfPresent loads subjects/<id>.json when the pack has a directory
// and the record exists. Missing ids report found=false so unconstrained
// external targets remain valid.
func (p *Pack) loadSubjectIfPresent(id string) (*Subject, bool, error) {
	if p == nil || p.Dir == "" || id == "" || id == "." || id == ".." ||
		strings.ContainsRune(id, filepath.Separator) || strings.ContainsRune(id, '/') {
		return nil, false, nil
	}
	s, err := p.LoadSubject(id)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return s, true, nil
}

func relationEntryID(entry map[string]any) string {
	id, _ := entry["id"].(string)
	return id
}

func relationEntryType(entry map[string]any) string {
	t, _ := entry["type"].(string)
	return t
}

// relationViolations checks one subject's relation entries for a declaration.
// Cardinality "one" is an upper bound; presence is still a requirement's job
// (minCount), so zero entries are not reported here. Target-type checking uses
// each entry's optional "type" field and, when the pack stores the target
// subject record, that record's declared type. Inverse checking requires the
// target subject record in the pack so reciprocity can be verified offline.
func relationViolations(p *Pack, s *Subject, decl *RelationDecl, entries []map[string]any) []relationViolation {
	if decl == nil || s == nil {
		return nil
	}
	var out []relationViolation
	if decl.Cardinality == CardinalityOne && len(entries) > 1 {
		out = append(out, relationViolation{
			code:      CodeRelationCardinality,
			predicate: decl.Predicate,
			message: fmt.Sprintf("relation %q has %d entries; cardinality is %q",
				decl.Predicate, len(entries), CardinalityOne),
		})
	}
	for i, entry := range entries {
		id := relationEntryID(entry)
		entryType := relationEntryType(entry)
		target, targetFound, err := p.loadSubjectIfPresent(id)
		if err != nil {
			out = append(out, relationViolation{
				code:      CodeRelationTargetType,
				predicate: decl.Predicate,
				message: fmt.Sprintf("relation %q entry %d target %q record is invalid: %v",
					decl.Predicate, i, id, err),
			})
			targetFound = false
		}

		typeReported := false
		if entryType != "" && decl.To != "" && entryType != decl.To {
			out = append(out, relationViolation{
				code:      CodeRelationTargetType,
				predicate: decl.Predicate,
				message: fmt.Sprintf("relation %q entry %d target %q has type %q; want %q",
					decl.Predicate, i, id, entryType, decl.To),
			})
			typeReported = true
		}
		if targetFound && decl.To != "" && target.Type != "" && target.Type != decl.To && !typeReported {
			out = append(out, relationViolation{
				code:      CodeRelationTargetType,
				predicate: decl.Predicate,
				message: fmt.Sprintf("relation %q entry %d target %q record type %q does not match %q",
					decl.Predicate, i, id, target.Type, decl.To),
			})
			typeReported = true
		}
		if targetFound && entryType != "" && target.Type != "" && entryType != target.Type && !typeReported {
			out = append(out, relationViolation{
				code:      CodeRelationTargetType,
				predicate: decl.Predicate,
				message: fmt.Sprintf("relation %q entry %d target %q declares type %q but subject record has type %q",
					decl.Predicate, i, id, entryType, target.Type),
			})
		}

		if decl.Inverse == "" {
			continue
		}
		if id == "" {
			out = append(out, relationViolation{
				code:      CodeRelationInverse,
				predicate: decl.Predicate,
				message: fmt.Sprintf("relation %q entry %d has no target id; inverse %q cannot be verified",
					decl.Predicate, i, decl.Inverse),
			})
			continue
		}
		if !targetFound {
			out = append(out, relationViolation{
				code:      CodeRelationInverse,
				predicate: decl.Predicate,
				message: fmt.Sprintf("relation %q entry %d target %q record is missing from the pack; inverse %q cannot be verified",
					decl.Predicate, i, id, decl.Inverse),
			})
			continue
		}
		back := false
		for _, te := range target.Relations[decl.Inverse] {
			if relationEntryID(te) == s.ID {
				back = true
				break
			}
		}
		if !back {
			out = append(out, relationViolation{
				code:      CodeRelationInverse,
				predicate: decl.Predicate,
				message: fmt.Sprintf("inverse relation %q is missing on target %q back to %q",
					decl.Inverse, id, s.ID),
			})
		}
	}
	return out
}

// ValidateSubjects scans <pack>/subjects/*.json in file-name order and
// reports every relation-constraint violation as a deterministic diagnostic.
// A missing subjects directory yields no diagnostics; the pack declaration
// itself is validated by Validate.
func (p *Pack) ValidateSubjects() []Diagnostic {
	if p == nil || p.Dir == "" {
		return []Diagnostic{}
	}
	subjectsDir := filepath.Join(p.Dir, "subjects")
	entries, err := os.ReadDir(subjectsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []Diagnostic{}
		}
		return []Diagnostic{{
			Code:    "subjects_unreadable",
			Path:    "subjects",
			Message: fmt.Sprintf("cannot read subjects directory: %v", err),
		}}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	diags := []Diagnostic{}
	for _, name := range names {
		rel := "subjects/" + name
		s, err := LoadSubject(filepath.Join(subjectsDir, name))
		if err != nil {
			diags = append(diags, Diagnostic{
				Code:    "subject_invalid",
				Path:    rel,
				Message: fmt.Sprintf("invalid subject record: %v", err),
			})
			continue
		}
		for i := range p.Relations {
			decl := &p.Relations[i]
			if decl.From != s.Type {
				continue
			}
			entries := s.Relations[decl.Predicate]
			for _, v := range relationViolations(p, s, decl, entries) {
				diags = append(diags, Diagnostic{
					Code:      v.code,
					Path:      rel,
					Subject:   s.ID,
					Predicate: v.predicate,
					Message:   v.message,
				})
			}
		}
	}
	return diags
}
